package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	dockerregistry "github.com/moby/moby/api/types/registry"
	mobyclient "github.com/moby/moby/client"
)

// pullLogin pulls image and returns the login that the engine received.
func pullLogin(t *testing.T, image string, registry *models.Registry) dockerregistry.AuthConfig {
	t.Helper()
	var header string
	pulled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/images/create") {
			pulled = true
			header = r.Header.Get("X-Registry-Auth")
		}
		w.Header().Set("Api-Version", "1.44")
	}))
	t.Cleanup(server.Close)
	cli, err := mobyclient.New(mobyclient.WithHost("tcp://" + strings.TrimPrefix(server.URL, "http://")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	c := &Client{client: cli, ctx: context.Background(), logger: logging.NewModuleLogger("test")}
	if err := c.PullImage(context.Background(), image, "", "", registry, nil); err != nil {
		t.Fatal(err)
	}
	if !pulled {
		t.Fatal("engine got no pull request")
	}
	var login dockerregistry.AuthConfig
	if header != "" {
		raw, err := base64.URLEncoding.DecodeString(header)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &login); err != nil {
			t.Fatal(err)
		}
	}
	return login
}

func TestPullImageLogin(t *testing.T) {
	for _, tt := range []struct {
		name, image, registry string
		public                bool
		server                string
	}{
		{"same registry", "registry.example:5000/org/app:1", "https://registry.example:5000/v2", false, "registry.example:5000"},
		{"docker hub", "docker.io/org/app:1", "https://index.docker.io/v1/", false, "docker.io"},
		{"no host is docker hub", "org/app:1", "docker.io", false, "docker.io"},
		{"public registry", "registry.example/org/app:1", "registry.example", true, ""},
		{"image of another registry", "other.example/org/app:1", "registry.example", false, ""},
		{"image without host", "org/app:1", "registry.example", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			login := pullLogin(t, tt.image, models.NewRegistry(1, tt.registry, tt.public, "user", "pass", ""))
			if login.ServerAddress != tt.server || (login.Username == "user" && login.Password == "pass") != (tt.server != "") {
				t.Fatalf("login of %q for user %q, want login of %q", login.ServerAddress, login.Username, tt.server)
			}
		})
	}
}
