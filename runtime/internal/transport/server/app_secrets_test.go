package server

import "testing"

func TestDaemonAppSecrets_AUserWithoutAKeyUsesTheOwnersKey(t *testing.T) {
	store := newSecretStore()
	store.set("owner", "shop", "MODEL_KEY", "owner-key")
	store.set("bob", "shop", "MODEL_KEY", "bob-key")
	store.set("bob", "other", "MODEL_KEY", "bob-other-key")
	s := daemonAppSecrets{store: store, owner: func(appID string) string {
		if appID == "shop" {
			return "owner"
		}
		return ""
	}}

	if v, ok := s.GetForUser("customer-42", "shop", "MODEL_KEY"); !ok || v != "owner-key" {
		t.Fatalf("a user of the app gets the key its owner set, got %q %v", v, ok)
	}
	if v, _ := s.GetForUser("bob", "shop", "MODEL_KEY"); v != "bob-key" {
		t.Fatalf("a user's own key wins over the owner's, got %q", v)
	}
	if v, ok := s.GetForUser("customer-42", "other", "MODEL_KEY"); ok {
		t.Fatalf("an app without an owner's key never borrows another user's key, got %q", v)
	}
}

func TestDaemonAppSecrets_TheEnvironmentComesLast(t *testing.T) {
	t.Setenv("MODEL_KEY", "env-key")
	store := newSecretStore()
	s := daemonAppSecrets{store: store, owner: func(string) string { return "owner" }}
	if v, _ := s.GetForUser("customer-42", "shop", "MODEL_KEY"); v != "env-key" {
		t.Fatalf("with no stored key the environment variable is used, got %q", v)
	}
	store.set("owner", "shop", "MODEL_KEY", "owner-key")
	if v, _ := s.GetForUser("customer-42", "shop", "MODEL_KEY"); v != "owner-key" {
		t.Fatalf("the owner's key wins over the environment, got %q", v)
	}
}
