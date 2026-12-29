package datastore

import (
	"errors"
	"os"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// The API server decides which revisions it still needs. A list token has to
// expire after its compaction, also on a node with few changes.
func TestCompactKeepsNoExtraRevisions(t *testing.T) {
	// A socket path has a length limit, so t.TempDir is too long.
	dir, err := os.MkdirTemp("/tmp", "edgelet-kube-compact-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	client := openClient(t, dir)
	put := func(key, value string) int64 {
		t.Helper()
		// The API server writes with a transaction.
		got, err := client.Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		var modified int64
		if len(got.Kvs) == 1 {
			modified = got.Kvs[0].ModRevision
		}
		resp, err := client.Txn(t.Context()).
			If(clientv3.Compare(clientv3.ModRevision(key), "=", modified)).
			Then(clientv3.OpPut(key, value)).
			Else(clientv3.OpGet(key)).
			Commit()
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Succeeded {
			t.Fatalf("%s was not written", key)
		}
		return resp.Header.Revision
	}

	old := put("/test/a", "1")
	compacted := put("/test/a", "2")
	kept := put("/test/a", "3")
	put("/test/b", "1")

	if _, err := client.Compact(t.Context(), compacted); err != nil {
		t.Fatal(err)
	}

	_, err = client.Get(t.Context(), "/test/", clientv3.WithPrefix(), clientv3.WithRev(old))
	if !errors.Is(err, rpctypes.ErrCompacted) {
		t.Fatalf("list at the old revision: %v, want %v", err, rpctypes.ErrCompacted)
	}
	list, err := client.Get(t.Context(), "/test/", clientv3.WithPrefix(), clientv3.WithRev(kept))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Kvs) != 1 || string(list.Kvs[0].Value) != "3" {
		t.Fatalf("list at a kept revision: %v", list.Kvs)
	}

	// A watch continues after the compacted revision without a gap.
	watch := client.Watch(t.Context(), "/test/", clientv3.WithPrefix(), clientv3.WithRev(kept))
	var values []string
	for len(values) < 2 {
		select {
		case resp := <-watch:
			if err := resp.Err(); err != nil {
				t.Fatal(err)
			}
			for _, event := range resp.Events {
				values = append(values, string(event.Kv.Key)+"="+string(event.Kv.Value))
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("watch events: %v", values)
		}
	}
	if values[0] != "/test/a=3" || values[1] != "/test/b=1" {
		t.Fatalf("watch events: %v", values)
	}
}

func openClient(t *testing.T, dir string) *clientv3.Client {
	t.Helper()
	store, err := Open(t.Context(), Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	client, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{store.Endpoint},
		DialTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}
