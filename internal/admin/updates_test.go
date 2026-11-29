package admin

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devXpro/homie/internal/store"
)

// TestUpdatesInTheBackground: without anyone pressing "check", the hub finds its own new release and its plugins'
// shortly after it starts, and the system info and the plugin summaries show them.
func TestUpdatesInTheBackground(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "homie.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Plugins().Create(ctx, store.Plugin{ID: "tv", Source: store.PluginGitHub, Repo: "devXpro/homie-tv",
		Version: "0.2.0", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(Options{Store: st, Host: newFakeHost(), Installer: &fakeInstaller{st: st}, Version: "0.2.0"},
		func(s *Server) { s.updateFirst, s.updateEvery = 10*time.Millisecond, time.Hour })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	waitUntil(t, "the background check", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.hubUpdate != nil && s.updates["tv"].latest == "0.3.0"
	})
	if u := s.systemInfo().Update; u == nil || u.Latest != "0.3.0" {
		t.Errorf("system update = %+v, want 0.3.0", u)
	}
	items, err := s.pluginSummaries(ctx)
	if err != nil || len(items) != 1 || items[0].Update == nil || items[0].Update.Latest != "0.3.0" {
		t.Errorf("plugin summaries = %+v, %v; want the tv plugin's update to 0.3.0", items, err)
	}
}

// TestHubCheckAlsoChecksPlugins: the "check for updates" of Settings looks for module updates too.
func TestHubCheckAlsoChecksPlugins(t *testing.T) {
	e := newEnv(t)
	r := e.do(call{method: "GET", path: "/plugins", tok: "tok-alice"})
	if expect(t, r, 200, ""); strings.Contains(r.raw, `"update"`) {
		t.Fatalf("an update before any check: %s", r.raw)
	}
	expect(t, e.do(call{method: "POST", path: "/system/check-update", tok: "tok-alice", body: `{}`}), 200, "")
	r = e.do(call{method: "GET", path: "/plugins", tok: "tok-alice"})
	if expect(t, r, 200, ""); !strings.Contains(r.raw, `"update":{"latest":"0.3.0"`) {
		t.Fatalf("plugins after the hub's check = %s", r.raw)
	}
}
