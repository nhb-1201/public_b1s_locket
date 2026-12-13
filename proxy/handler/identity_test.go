package handler

import (
	"encoding/base64"
	"testing"
	"time"
)

func fakeJWT(payload string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc([]byte(payload)) + ".chu-ky-gia"
}

func TestFirebaseUIDFromAuth(t *testing.T) {
	if got := FirebaseUIDFromAuth("Bearer " + fakeJWT(`{"user_id":"uid-abc","sub":"uid-abc"}`)); got != "uid-abc" {
		t.Fatalf("user_id: %q", got)
	}
	if got := FirebaseUIDFromAuth("Bearer " + fakeJWT(`{"sub":"sub-xyz"}`)); got != "sub-xyz" {
		t.Fatalf("sub: %q", got)
	}
	if got := FirebaseUIDFromAuth("Bearer " + fakeJWT(`{"localId":"local-1"}`)); got != "local-1" {
		t.Fatalf("localId: %q", got)
	}
	for _, bad := range []string{"", "Bearer khong-phai-jwt", "Basic abc", "Bearer a.b"} {
		if got := FirebaseUIDFromAuth(bad); got != "" {
			t.Fatalf("%q phải trả rỗng, được %q", bad, got)
		}
	}
}

func TestUsernameDirectoryLearnLookupTTL(t *testing.T) {
	d := NewUsernameDirectory()
	if got := d.Lookup("uid1"); got != "" {
		t.Fatalf("chưa học phải rỗng: %q", got)
	}
	d.Learn("uid1", "@TenNguoiDung")
	if got := d.Lookup("uid1"); got != "tennguoidung" {
		t.Fatalf("phải chuẩn hoá lowercase/bỏ @: %q", got)
	}
	// uid rỗng hoặc username rỗng thì bỏ qua.
	d.Learn("", "x")
	d.Learn("uid2", "")
	if got := d.Lookup("uid2"); got != "" {
		t.Fatalf("không học được khi thiếu dữ liệu: %q", got)
	}
	// Hết TTL → quên.
	d.ttl = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	if got := d.Lookup("uid1"); got != "" {
		t.Fatalf("hết TTL phải quên: %q", got)
	}
}
