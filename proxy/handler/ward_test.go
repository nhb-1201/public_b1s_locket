package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

func TestExtractUsernamesJSON(t *testing.T) {
	body := []byte(`{"data":{"username":"@Alice","profile":{"user_name":"bob"}},"friends":[{"username":"carol"},{"username":"alice"}]}`)
	got := ExtractUsernamesJSON(body)
	sort.Strings(got) // thu tu quet map trong Go la ngau nhien — so sanh theo tap hop
	joined := strings.Join(got, ",")
	if joined != "alice,bob,carol" {
		t.Fatalf("want alice,bob,carol got %q", joined)
	}
	if ExtractUsernamesJSON([]byte("not-json")) != nil {
		t.Fatal("invalid JSON phai tra nil")
	}
	if ExtractUsernamesJSON(nil) != nil {
		t.Fatal("body rong phai tra nil")
	}
}

func TestIsOwnProfilePath(t *testing.T) {
	cases := map[string]bool{
		"/v1/changeProfileInfo": true,
		"/api/profile/me":       true,
		"/v1/currentUser":       true,
		"/v1/getMoments":        false,
		"/v1/getFriends":        false,
		"/storage/o/photo.png":  false,
	}
	for path, want := range cases {
		if got := IsOwnProfilePath(path); got != want {
			t.Errorf("IsOwnProfilePath(%q)=%v want %v", path, got, want)
		}
	}
}

func TestWardLockdownStripsGoldOnly(t *testing.T) {
	body := []byte(`{"data":{"uid":"u1","username":"stranger","is_gold":true,"has_gold":true,"badge":"locket_gold","badge_tier":"gold","show_badge":true,"is_locked":false,"unlocked":true}}`)
	out := string(WardLockdown(body))
	for _, bad := range []string{`"badge":"locket_gold"`, `"is_gold":true`, `"has_gold":true`} {
		if strings.Contains(out, bad) {
			t.Fatalf("ward lockdown con chua %s: %s", bad, out)
		}
	}
	for _, want := range []string{`"b1s_ward_register_required":true`, "https://b1s.id.vn/locketvip", `"is_locked":false`, `"unlocked":true`} {
		if !strings.Contains(out, want) {
			t.Fatalf("ward lockdown thieu hoac dung sai %s: %s", want, out)
		}
	}
	if strings.Contains(out, "feature_discovery_popup_config") {
		t.Fatalf("v2 khong duoc nhet popup config vao JSON profile: %s", out)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("output khong phai JSON: %v", err)
	}
	if WardLockdown([]byte("junk")) == nil || string(WardLockdown([]byte("junk"))) != "junk" {
		t.Fatal("JSON loi phai tra nguyen ban")
	}
}

func TestWardChangeProfileLockdownHasNoGoldBadge(t *testing.T) {
	out := string(WardChangeProfileLockdownResponse())
	if strings.Contains(out, `"badge":"locket_gold"`) {
		t.Fatalf("lockdown profile van co badge Gold: %s", out)
	}
	if !strings.Contains(out, WardRegisterURL) {
		t.Fatalf("lockdown profile thieu register url: %s", out)
	}
}

func TestWardCheckerApprovedListAndFailOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-B1s-Proxy-Secret") != "s3cr3t" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"usernames":["Alice","bob_1"],"count":2}}`))
	}))
	defer srv.Close()

	disabled := NewWardChecker(false, srv.URL, "s3cr3t")
	if !disabled.IsApproved("anyone") {
		t.Fatal("ward tat phai fail-open")
	}

	checker := NewWardChecker(true, srv.URL, "s3cr3t")
	if !checker.IsApproved("alice") {
		t.Fatal("cache trong phai fail-open")
	}
	if err := checker.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh loi: %v", err)
	}
	if !checker.IsApproved("@ALICE") || !checker.IsApproved("bob_1") {
		t.Fatal("username da duyet phai pass (normalize @ + case)")
	}
	if checker.IsApproved("stranger") {
		t.Fatal("username chua duyet phai bi chan khi cache da co")
	}
	if !checker.IsAnyApproved([]string{"stranger", "alice"}) {
		t.Fatal("co it nhat mot username duoc duyet phai pass")
	}
	if checker.IsAnyApproved([]string{"stranger"}) {
		t.Fatal("tat ca deu chua duyet phai fail")
	}
	if !checker.IsAnyApproved(nil) {
		t.Fatal("khong trich duoc username phai fail-open")
	}
}

func TestWardCheckerWrongSecretKeepsCacheEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	checker := NewWardChecker(true, srv.URL, "wrong")
	if err := checker.Refresh(context.Background()); err == nil {
		t.Fatal("secret sai phai loi")
	}
	if !checker.IsApproved("anyone") {
		t.Fatal("refresh loi + chua fetch duoc lan nao phai fail-open")
	}
}

func TestWardCheckerEmptyListStillEnforcesAfterFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"usernames":[],"count":0}}`))
	}))
	defer srv.Close()
	checker := NewWardChecker(true, srv.URL, "s3cr3t")
	if !checker.IsApproved("anyone") {
		t.Fatal("chua fetch phai fail-open")
	}
	if err := checker.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh loi: %v", err)
	}
	if checker.IsApproved("anyone") {
		t.Fatal("da fetch thanh cong danh sach rong hop le phai enforce (chan chua dang ky)")
	}
}
