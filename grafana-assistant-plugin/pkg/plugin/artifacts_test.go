//go:build linux

package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

type capture struct {
	bytes.Buffer
	status  int
	headers map[string][]string
}

func (c *capture) Send(r *backend.CallResourceResponse) error {
	if c.status == 0 {
		c.status = r.Status
		c.headers = r.Headers
	}
	_, err := c.Write(r.Body)
	return err
}

func TestArtifacts(t *testing.T) {
	s := DefaultSettings()
	s.WorkspacePath = t.TempDir()
	pc := backend.PluginContext{OrgID: 1, User: &backend.User{Login: "alice"}}
	d, err := newOutput(s, pc)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(d.path(), "看板 1.csv")
	data := bytes.Repeat([]byte{0, 1, 2, 255}, 150000)
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(s.WorkspacePath, "secret")
	if err = os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(secret, filepath.Join(d.path(), "link")); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(secret, filepath.Join(d.path(), "hard")); err != nil {
		t.Fatal(err)
	}
	files, err := d.collect("hello")
	if err != nil || len(files) != 2 {
		t.Fatalf("files=%v err=%v", files, err)
	}
	var id string
	for _, f := range files {
		if f.Name == "看板 1.csv" {
			id = f.ID
		}
	}
	get := func(actor backend.PluginContext, id string, want int) *capture {
		t.Helper()
		c := new(capture)
		req := &backend.CallResourceRequest{Method: "GET", Path: "api/artifacts/" + id, PluginContext: actor}
		if err := New().route(context.Background(), req, c, s); err != nil || c.status != want {
			t.Fatalf("status=%d err=%v", c.status, err)
		}
		return c
	}
	c := get(pc, id, 200)
	if !bytes.Equal(c.Bytes(), data) || !strings.HasPrefix(c.headers["Content-Disposition"][0], "attachment") {
		t.Fatal("bad download")
	}
	get(backend.PluginContext{}, id, 404)
	get(backend.PluginContext{OrgID: 2, User: pc.User}, id, 404)
	get(backend.PluginContext{OrgID: 1, User: &backend.User{Login: "bob"}}, id, 404)
	for _, name := range []string{"../secret", "/etc/passwd", "link", "hard", ".env", "a\\b", "bad\r\nheader"} {
		get(pc, d.turn+"/"+base64.RawURLEncoding.EncodeToString([]byte(name)), 404)
	}
	if err = os.Rename(d.path(), d.path()+"-old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(d.path()+"-old", d.path()); err != nil {
		t.Fatal(err)
	}
	get(pc, id, 404)
}

func TestProgressAndTimeout(t *testing.T) {
	ctx, pulse, cancel := watchProgress(context.Background(), 200*time.Millisecond)
	defer cancel()
	for i := 0; i < 6; i++ {
		time.Sleep(50 * time.Millisecond)
		pulse()
	}
	if ctx.Err() != nil {
		t.Fatalf("active turn expired: %v", ctx.Err())
	}
	select {
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), errAgentIdle) {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(time.Second):
		t.Fatal("no idle timeout")
	}
	parent, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	ctx, _, cancel = watchProgress(parent, time.Second)
	defer cancel()
	<-ctx.Done()
	if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatal(context.Cause(ctx))
	}
}
