package config

import "testing"

func TestLoad_TheDatabaseConnectionsFollowTheirOwnSettingThenTheGateways(t *testing.T) {
	for _, tc := range []struct {
		own, gateway string
		want         int32
	}{
		{"", "", 0},
		{"", "40", 40},
		{"15", "40", 15},
		{"99999999999", "40", 40},
		{"-1", "", 0},
	} {
		t.Setenv("TIDE_MODAL_DB_MAX_CONNS", tc.own)
		t.Setenv("TIDE_GATEWAY_DB_MAX_CONNS", tc.gateway)
		if got := Load().DBMaxConns; got != tc.want {
			t.Errorf("own %q, gateway %q: %d connections, want %d", tc.own, tc.gateway, got, tc.want)
		}
	}
}
