package registry

import "testing"

func TestParseChallenge(t *testing.T) {
	h := `Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/busybox:pull"`
	ch := parseChallenge(h)
	if ch == nil {
		t.Fatal("expected non-nil challenge")
	}
	if ch.Realm != "https://auth.docker.io/token" {
		t.Errorf("realm = %q", ch.Realm)
	}
	if ch.Service != "registry.docker.io" {
		t.Errorf("service = %q", ch.Service)
	}
	if ch.Scope != "repository:library/busybox:pull" {
		t.Errorf("scope = %q", ch.Scope)
	}
}

func TestParseChallengeNonBearer(t *testing.T) {
	if parseChallenge(`Basic realm="x"`) != nil {
		t.Error("non-bearer challenge should return nil")
	}
	if parseChallenge("") != nil {
		t.Error("empty challenge should return nil")
	}
}
