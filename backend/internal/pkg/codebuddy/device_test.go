package codebuddy

import (
	"net/http"
	"strings"
	"testing"
)

func TestDeriveDeviceIDStableAndLowerCaseUUID(t *testing.T) {
	a := DeriveDeviceID("user-uid-1")
	b := DeriveDeviceID("user-uid-1")
	if a != b {
		t.Fatalf("DeriveDeviceID not stable: %q vs %q", a, b)
	}
	if len(a) != 36 || strings.ToLower(a) != a {
		t.Fatalf("DeriveDeviceID = %q, want 36-char lowercase uuid", a)
	}
	if DeriveDeviceID("user-uid-2") == a {
		t.Fatal("DeriveDeviceID must differ by seed")
	}
}

func TestResolveDeviceIDPrecedence(t *testing.T) {
	t.Setenv("WORKBUDDY_DEVICE_ID", "")
	stored := "11111111-2222-4333-8444-555555555555"
	if got := ResolveDeviceID(stored, "uid-1"); got != stored {
		t.Fatalf("ResolveDeviceID(stored) = %q, want stored", got)
	}
	t.Setenv("WORKBUDDY_DEVICE_ID", "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	if got := ResolveDeviceID("", "uid-1"); got != "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" {
		t.Fatalf("ResolveDeviceID(env) = %q", got)
	}
	t.Setenv("WORKBUDDY_DEVICE_ID", "")
	if got := ResolveDeviceID("not-a-uuid", "uid-1"); got != DeriveDeviceID("uid-1") {
		t.Fatalf("ResolveDeviceID fallback = %q", got)
	}
}

func TestApplyDeviceHeaders(t *testing.T) {
	t.Setenv("WORKBUDDY_DEVICE_PLATFORM_VERSION", "")
	t.Setenv("WORKBUDDY_CLIENT_PLATFORM", "")
	h := http.Header{}
	id := "11111111-2222-4333-8444-555555555555"
	ApplyDeviceHeaders(h, id)
	if h.Get("X-Device-Id") != id || h.Get("X-Channel-Device-Id") != id {
		t.Fatalf("device id headers = %q / %q", h.Get("X-Device-Id"), h.Get("X-Channel-Device-Id"))
	}
	if name := h.Get("X-Device-Name"); name == "" || strings.Contains(name, " ") {
		t.Fatalf("X-Device-Name = %q, want encodeURIComponent (no raw spaces)", name)
	}
	if got := h.Get("X-Client-Platform-Version"); got != "macos/15.6" {
		t.Fatalf("X-Client-Platform-Version = %q, want macos/15.6", got)
	}
}

func TestApplyDeviceTokenOmitsWhenEmpty(t *testing.T) {
	t.Setenv("WORKBUDDY_DEVICE_TOKEN", "")
	h := http.Header{}
	ApplyDeviceToken(h, "")
	if _, ok := h["X-Device-Token"]; ok {
		t.Fatal("X-Device-Token must be omitted when no token is available")
	}
	ApplyDeviceToken(h, "v3:abc")
	if h.Get("X-Device-Token") != "v3:abc" {
		t.Fatalf("X-Device-Token = %q", h.Get("X-Device-Token"))
	}
}

func TestDeviceTokenFromCredentialAndEnv(t *testing.T) {
	t.Setenv("WORKBUDDY_DEVICE_TOKEN", "")
	if got := DeviceTokenFrom("v3:cred"); got != "v3:cred" {
		t.Fatalf("credential token = %q", got)
	}
	t.Setenv("WORKBUDDY_DEVICE_TOKEN", "v3:env")
	if got := DeviceTokenFrom(""); got != "v3:env" {
		t.Fatalf("env token = %q", got)
	}
	if got := DeviceTokenFrom("v3:cred"); got != "v3:cred" {
		t.Fatalf("credential must win over env, got %q", got)
	}
}
