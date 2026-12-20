package dbaccess

import (
	"net"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

func TestGuardTableAccess_BlocksCommaJoinBypass(t *testing.T) {
	pol := SecurityPolicy{
		Mode:          "read_only",
		AllowedTables: []string{"public_products"},
	}
	if err := guardStatement("SELECT * FROM public_products WHERE id = 1", pol); err != nil {
		t.Fatalf("allowed table query rejected: %v", err)
	}
	for _, q := range []string{
		"SELECT * FROM public_products, secret_payroll",
		"SELECT a.*, b.* FROM public_products a, \"secret_payroll\" b WHERE a.id = b.id",
	} {
		if err := guardStatement(q, pol); err == nil {
			t.Fatalf("comma-join bypass %q was not blocked by AllowedTables", q)
		}
	}
}

func TestMySQLNativeDSN_ForcesAllowAllFilesFalse(t *testing.T) {
	for _, raw := range []string{
		"mysql://u:p@db.example.com:3306/app?allowAllFiles=true&tls=true",
		"u:p@tcp(db.example.com:3306)/app?allowAllFiles=true",
		"u:p@tcp(db.example.com:3306)/app",
	} {
		got := mysqlNativeDSN(raw)
		if strings.Contains(got, "allowAllFiles=true") || !strings.Contains(got, "allowAllFiles=false") {
			t.Fatalf("mysqlNativeDSN(%q) = %q, must force allowAllFiles=false", raw, got)
		}
	}
}

func TestSafeHTTP_BlocksNAT64EmbeddedIPv4(t *testing.T) {
	ip := net.ParseIP("64:ff9b::a9fe:a9fe")
	if ip == nil || !safehttp.BlockedIP(ip) {
		t.Fatalf("NAT64 metadata address %v must be blocked", ip)
	}
}
