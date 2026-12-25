package config

import "testing"

func TestServesDashboard_OnlyWhenAskedOrWhenTheGatewayListensOnThisMachineOnly(t *testing.T) {
	for _, c := range []struct {
		mode, addr string
		want       bool
	}{
		{"auto", ":8002", false},
		{"auto", "0.0.0.0:8002", false},
		{"auto", "192.168.1.4:8002", false},
		{"auto", "127.0.0.1:8002", true},
		{"auto", "localhost:8002", true},
		{"auto", "[::1]:8002", true},
		{"on", ":8002", true},
		{"off", "127.0.0.1:8002", false},
	} {
		if got := (Config{Dashboard: c.mode, ListenAddr: c.addr}).ServesDashboard(); got != c.want {
			t.Errorf("%s on %s: %v, want %v", c.mode, c.addr, got, c.want)
		}
	}
	t.Setenv("TIDE_GATEWAY_DASHBOARD", "")
	if Load().Dashboard != "auto" {
		t.Error("auto is the default")
	}
}
