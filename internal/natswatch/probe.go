package natswatch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Paths the probe reads; variables so tests can point them elsewhere.
var (
	procRoot    = "/proc"
	volumesRoot = "/var/lib/edgelet/volumes"
)

var (
	accountJWT  = regexp.MustCompile(`^A[A-Z0-9]{55}\.jwt$`)
	resolverDir = regexp.MustCompile(`(?s)resolver\s*[:=]?\s*\{[^}]*?\bdir\s*[:=]\s*"?([^"\s,}]+)`)
)

// Probe looks at the node's nats-server: the process, its files as its container
// sees them, and its monitoring endpoint, reached on the container's address. It
// needs no tool inside the image.
func Probe(uuid string) Observation {
	pid, args, err := findServer()
	if err != nil {
		return Observation{Err: err.Error()}
	}
	conf, port := ParseArgs(args)
	if conf == "" || port == 0 {
		return Observation{Err: "nats-server runs without -c or -m: " + strings.Join(args, " ")}
	}
	root := filepath.Join(procRoot, strconv.Itoa(pid), "root")
	st, err := os.Stat(root + conf)
	if err != nil {
		return Observation{Err: "cannot read its configuration file: " + err.Error()}
	}
	o := Observation{ConfMtime: st.ModTime(), Loaded: map[string]bool{}}

	addr := "127.0.0.1"
	if trie, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "net", "fib_trie")); err == nil {
		if ip := LocalAddress(string(trie)); ip != "" {
			addr = ip
		}
	}
	base := "http://" + net.JoinHostPort(addr, strconv.Itoa(port))
	client := &http.Client{Timeout: 5 * time.Second}

	var varz struct {
		ConfigLoadTime time.Time `json:"config_load_time"`
	}
	if err := getJSON(client, base+"/varz", &varz); err != nil {
		return Observation{Err: "its monitoring endpoint does not answer: " + err.Error()}
	}
	if varz.ConfigLoadTime.IsZero() {
		return Observation{Err: "the server reports no config_load_time"}
	}
	o.LoadTime = varz.ConfigLoadTime

	var accountz struct {
		Accounts []string `json:"accounts"`
	}
	if err := getJSON(client, base+"/accountz", &accountz); err == nil {
		for _, a := range accountz.Accounts {
			o.Loaded[a] = true
		}
	}
	if text, err := os.ReadFile(root + conf); err == nil {
		if m := resolverDir.FindStringSubmatch(string(text)); m != nil {
			if entries, err := os.ReadDir(root + m[1]); err == nil {
				for _, e := range entries {
					if accountJWT.MatchString(e.Name()) {
						o.JWTs = append(o.JWTs, strings.TrimSuffix(e.Name(), ".jwt"))
					}
				}
			}
		}
	}
	o.Stale = staleCopies(uuid)
	o.FetchFailed = fetchFailed(filepath.Join(containerLogDir, uuid, "0.log"))
	return o
}

// containerLogDir is where Edgelet writes each microservice's container log.
var containerLogDir = "/var/log/edgelet/containers"

// fetchFailed returns the last "Account fetch failed" line the server logged
// since its last start ("Server is ready"), from the tail of its container log.
func fetchFailed(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const tail = 512 << 10
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		_, _ = f.Seek(st.Size()-tail, 0)
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	text := string(buf)
	if i := strings.LastIndex(text, "Server is ready"); i >= 0 {
		text = text[i:]
	}
	last := ""
	for _, line := range strings.Split(text, "\n") {
		if j := strings.Index(line, "Account fetch failed"); j >= 0 {
			last = strings.TrimSpace(line[j:])
			if len(last) > 160 {
				last = last[:160]
			}
		}
	}
	return last
}

// findServer returns the first nats-server process started with a configuration file.
func findServer() (int, []string, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, nil, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "nats-server" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if conf, _ := ParseArgs(args); conf != "" {
			return pid, args, nil
		}
	}
	return 0, nil, fmt.Errorf("no nats-server is running")
}

// ParseArgs returns the configuration file (-c) and monitoring port (-m) of a
// nats-server command line.
func ParseArgs(args []string) (string, int) {
	conf, port := "", 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func(flag string) (string, bool) {
			if a == flag && i+1 < len(args) {
				i++
				return args[i], true
			}
			if strings.HasPrefix(a, flag+"=") {
				return strings.TrimPrefix(a, flag+"="), true
			}
			return "", false
		}
		if v, ok := val("-c"); ok {
			conf = v
		} else if v, ok := val("--config"); ok {
			conf = v
		} else if v, ok := val("-m"); ok {
			port, _ = strconv.Atoi(v)
		} else if v, ok := val("--http_port"); ok {
			port, _ = strconv.Atoi(v)
		}
	}
	return conf, port
}

// LocalAddress returns the first non-loopback IPv4 address a network namespace
// owns, from its /proc/<pid>/net/fib_trie: an address line ("|-- 172.18.0.24")
// followed by "/32 host LOCAL".
func LocalAddress(trie string) string {
	prev := ""
	sc := bufio.NewScanner(strings.NewReader(trie))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "/32 host LOCAL") {
			if ip := net.ParseIP(prev); ip != nil && ip.To4() != nil && !ip.IsLoopback() {
				return prev
			}
		}
		if f := strings.Fields(line); len(f) == 2 && (f[0] == "|--" || f[0] == "+--") {
			prev = f[1]
		}
	}
	return ""
}

// staleCopies compares each config map the microservice has a copy of with the
// node's: both are a ..data symlink naming the versioned directory in use.
func staleCopies(uuid string) []string {
	dir := filepath.Join(volumesRoot, "microservices", uuid, "volumes", "edgelet.iofog.org~configmap")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var stale []string
	for _, e := range entries {
		mine, err1 := os.Readlink(filepath.Join(dir, e.Name(), "..data"))
		node, err2 := os.Readlink(filepath.Join(volumesRoot, "configMaps", e.Name(), "..data"))
		if err1 == nil && err2 == nil && mine != node {
			stale = append(stale, e.Name())
		}
	}
	return stale
}

func getJSON(client *http.Client, url string, into any) error {
	resp, err := client.Get(url) // #nosec G107 -- the node's own NATS monitoring endpoint
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}
