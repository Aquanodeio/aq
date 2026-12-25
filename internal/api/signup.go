package api

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
)

// Sign-up talks to the server's auth routes, which live beside /api/v1 at /api/auth and answer in
// their own shape ({code, message} on failure, no envelope).

// AuthError is a refusal from the auth routes. Code is the server's stable name for it.
type AuthError struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *AuthError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("request failed (HTTP %d)", e.Status)
}

func (c *Client) authPost(path string, body any) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(c.BaseURL, "/v1") + "/auth"
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	setUserAgent(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	authErr := &AuthError{Status: resp.StatusCode}
	if json.Unmarshal(raw, authErr) != nil {
		return nonJSONError(resp.StatusCode, raw)
	}
	return authErr
}

// SignUpEmail creates an account and has the server email a 6-digit code. The password is random
// and never kept: the emailed code proves the address, and a person who later wants the console
// signs in with Google or GitHub, or sets a password through "Forgot password".
func (c *Client) SignUpEmail(email string) error {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	name, _, _ := strings.Cut(email, "@")
	return c.authPost("/sign-up/email", map[string]string{
		"email":    email,
		"name":     name,
		"password": base64.RawURLEncoding.EncodeToString(secret),
	})
}

// ResendSignUpCode emails a fresh code for an address that has signed up and not verified yet.
func (c *Client) ResendSignUpCode(email string) error {
	return c.authPost("/email-otp/send-verification-otp", map[string]string{
		"email": email,
		"type":  "email-verification",
	})
}

// VerifySignUpCode checks the emailed code and returns a client holding the signed-in session the
// server opens for it. The session lives in memory only, for the calls that finish sign-up.
func (c *Client) VerifySignUpCode(email, code string) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	h := *c.HTTP
	h.Jar = jar
	session := &Client{BaseURL: c.BaseURL, HTTP: &h}
	if err := session.authPost("/email-otp/verify-email", map[string]string{"email": email, "otp": code}); err != nil {
		return nil, err
	}
	return session, nil
}

// DefaultTeamID returns the signed-in user's default team.
func (c *Client) DefaultTeamID() (string, error) {
	var out struct {
		DefaultTeamID string `json:"defaultTeamId"`
	}
	if err := c.getJSON("/teams", &out); err != nil {
		return "", err
	}
	if out.DefaultTeamID == "" {
		return "", fmt.Errorf("the server returned no team for this account")
	}
	return out.DefaultTeamID, nil
}

// SetTeamLine picks the team's product: "general" (Aquanode Run) or "comfy" (Aquanode Create).
func (c *Client) SetTeamLine(teamID, line string) error {
	return c.patchJSON("/teams/"+teamID, map[string]string{"line": line}, nil)
}

// ApproveDevice approves a pairing for a team, as the console's Connect CLI page does.
func (c *Client) ApproveDevice(userCode, teamID string) error {
	return c.postJSON("/api-keys/device/approve", map[string]string{"userCode": userCode, "teamId": teamID}, nil)
}
