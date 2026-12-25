package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Aquanodeio/aq/internal/config"
)

// signupServer fakes the server's auth, teams and pairing routes. The routes behind a session
// refuse a request without the cookie that verify-email sets.
type signupServer struct {
	calls     []string
	line      string
	existing  bool
	failPatch bool
}

func (s *signupServer) start(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	handle := func(pattern string, session bool, h func(w http.ResponseWriter, body map[string]string)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s.calls = append(s.calls, pattern)
			if _, err := r.Cookie("better-auth.session_token"); session && err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"success":false,"error":"no session"}`))
				return
			}
			body := map[string]string{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			h(w, body)
		})
	}
	refuse := func(w http.ResponseWriter, status int, code, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": msg})
	}
	handle("POST /api/auth/sign-up/email", false, func(w http.ResponseWriter, body map[string]string) {
		if s.existing {
			refuse(w, 422, "USER_ALREADY_EXISTS_USE_ANOTHER_EMAIL", "User already exists.")
			return
		}
		if len(body["password"]) < 32 || body["name"] != "ada" {
			t.Errorf("sign-up body: name %q, password of %d characters", body["name"], len(body["password"]))
		}
		_, _ = w.Write([]byte(`{"token":"t"}`))
	})
	handle("POST /api/auth/email-otp/send-verification-otp", false, func(w http.ResponseWriter, _ map[string]string) {
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	handle("POST /api/auth/email-otp/verify-email", false, func(w http.ResponseWriter, body map[string]string) {
		if body["otp"] != "123456" || body["email"] != "ada@corp.dev" {
			refuse(w, 400, "INVALID_OTP", "Invalid OTP")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "better-auth.session_token", Value: "s", Path: "/"})
		_, _ = w.Write([]byte(`{"status":true}`))
	})
	handle("GET /api/v1/teams", true, func(w http.ResponseWriter, _ map[string]string) {
		writeData(w, map[string]any{"defaultTeamId": "team-1", "teams": []any{}})
	})
	handle("PATCH /api/v1/teams/team-1", true, func(w http.ResponseWriter, body map[string]string) {
		if s.failPatch {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"success":false,"error":"boom"}`))
			return
		}
		s.line = body["line"]
		writeData(w, map[string]any{"id": "team-1", "line": body["line"]})
	})
	handle("POST /api/v1/api-keys/device/start", false, func(w http.ResponseWriter, _ map[string]string) {
		writeData(w, map[string]any{"deviceCode": "d", "userCode": "ABCD-EFGH"})
	})
	handle("POST /api/v1/api-keys/device/approve", true, func(w http.ResponseWriter, body map[string]string) {
		if body["userCode"] != "ABCD-EFGH" || body["teamId"] != "team-1" {
			t.Errorf("approve body: %v", body)
		}
		writeData(w, map[string]any{})
	})
	handle("POST /api/v1/api-keys/device/token", false, func(w http.ResponseWriter, _ map[string]string) {
		writeData(w, map[string]any{"status": "approved", "token": "aq_sk_new", "teamId": "team-1", "scopes": []string{"deploy", "storage"}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/api/v1"
}

func TestSignupInTwoStepsSavesACredential(t *testing.T) {
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	s := &signupServer{}
	url := s.start(t)
	var out bytes.Buffer

	if err := runSignup(signupOptions{apiURL: url, email: "ada@corp.dev", line: lineRun, out: &out}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "aq signup --code") {
		t.Fatalf("step one must say how to finish, got %q", out.String())
	}
	if err := runSignup(signupOptions{apiURL: url, code: "000000", out: &out}); err == nil || !strings.Contains(err.Error(), "Invalid OTP") {
		t.Fatalf("wrong code: got %v", err)
	}
	// The wrong code must leave the sign-up waiting.
	if err := runSignup(signupOptions{apiURL: url, code: "123456", out: &out}); err != nil {
		t.Fatal(err)
	}
	cred, err := config.Load()
	if err != nil || cred == nil || cred.Token != "aq_sk_new" || cred.TeamID != "team-1" || cred.APIURL != url {
		t.Fatalf("credential = %+v, err %v", cred, err)
	}
	if s.line != "general" {
		t.Fatalf("--run must set the general line, got %q", s.line)
	}
	path, _ := pendingSignupPath()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the pending file must be gone")
	}
}

func TestSignupPromptsForEverythingOnATerminal(t *testing.T) {
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	s := &signupServer{}
	answers := map[string]string{"Email": "Ada@corp.dev", "Which product, run or create": "create", "Code": "123456"}
	err := runSignup(signupOptions{
		apiURL: s.start(t), out: &bytes.Buffer{},
		prompt: func(label string) (string, error) { return answers[label], nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.line != "comfy" {
		t.Fatalf("create must set the comfy line, got %q", s.line)
	}
}

func TestSignupSameEmailAgainResendsTheCode(t *testing.T) {
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	s := &signupServer{}
	url := s.start(t)
	for i := 0; i < 2; i++ {
		// The second call gives no product: the first answer is kept.
		line := map[int]string{0: lineCreate}[i]
		if err := runSignup(signupOptions{apiURL: url, email: "ada@corp.dev", line: line, out: &bytes.Buffer{}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.calls) != 2 || !strings.HasSuffix(s.calls[1], "send-verification-otp") {
		t.Fatalf("calls = %v", s.calls)
	}
}

func TestSignupRefusals(t *testing.T) {
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	s := &signupServer{existing: true}
	url := s.start(t)
	for name, tc := range map[string]struct {
		o    signupOptions
		want string
	}{
		"existing account": {signupOptions{email: "ada@corp.dev", line: lineRun}, "aq login"},
		"no product":       {signupOptions{email: "ada@corp.dev"}, "--run"},
		"code first":       {signupOptions{code: "123456"}, "no sign-up is waiting"},
	} {
		tc.o.apiURL, tc.o.out = url, &bytes.Buffer{}
		if err := runSignup(tc.o); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

func TestSignupFailureAfterTheCodePointsAtLogin(t *testing.T) {
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	s := &signupServer{failPatch: true}
	url := s.start(t)
	_ = runSignup(signupOptions{apiURL: url, email: "ada@corp.dev", line: lineRun, out: &bytes.Buffer{}})
	err := runSignup(signupOptions{apiURL: url, code: "123456", out: &bytes.Buffer{}})
	if err == nil || !strings.Contains(err.Error(), "aq login") {
		t.Fatalf("got %v", err)
	}
}
