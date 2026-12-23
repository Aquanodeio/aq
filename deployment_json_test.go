package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Aquanodeio/aq/internal/config"
)

const (
	jsonRunning = `{"id":7,"name":"train","status":"ACTIVE","created_at":"2026-12-23T10:00:00.000Z","provider":"aws","region":"Ireland","region_code":"eu-west-1","spot":true,"gpu":"L4","gpu_count":1,"provider_list_price_per_hour":0.41,"ssh_login_user":"ubuntu","app_url":"https://app.example","service_urls":[{"url":"ssh://203.0.113.7:22","port":22}],"service_credentials":{"url":"https://x","username":"admin","password":"hunter2"},"api_key":"hunter2"}`
	jsonRefused = `{"id":8,"name":"train","status":"FAILED","fail_code":"no_spot_capacity","fail_reason":"AWS had no Spot L4 free.","created_at":"2026-12-23T09:00:00.000Z","closed_at":"2026-12-23T09:00:20.000Z","provider":"aws","region":"Ireland","spot":false}`
	jsonSparse  = `{"id":9,"status":"ACTIVE","region":"Ireland","price_per_second":"0.0001","currency":"AKT"}`
)

// jsonServer serves the rows on both routes; list and status are the same rows.
func jsonServer(t *testing.T, listStatus int, rows ...string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
		if listStatus != 0 {
			writeError(w, listStatus, "down")
			return
		}
		fmt.Fprintf(w, `{"success":true,"data":[%s]}`, strings.Join(rows, ","))
	})
	for _, row := range rows {
		var head struct{ ID int }
		if err := json.Unmarshal([]byte(row), &head); err != nil {
			t.Fatal(err)
		}
		mux.HandleFunc(fmt.Sprintf("/deployments/%d/status", head.ID), func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"success":true,"data":{"deployment":%s}}`, row)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("AQ_API_URL", srv.URL)
	t.Setenv("AQ_CONFIG_DIR", t.TempDir())
	if err := config.Save(&config.Credential{APIURL: srv.URL, Token: "t", TeamID: "team-1"}); err != nil {
		t.Fatal(err)
	}
	return srv.URL
}

// stdoutOf runs a command and returns exactly what it put on stdout.
func stdoutOf(t *testing.T, run func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := run()
	os.Stdout = old
	w.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), runErr
}

func TestLsAndStatusJSONCarryTheSameObject(t *testing.T) {
	jsonServer(t, 0, jsonRunning, jsonRefused, jsonSparse)
	want := map[int]string{
		7: `{"id":7,"name":"train","status":"ACTIVE","created_at":"2026-12-23T10:00:00.000Z","provider":"aws","region":"eu-west-1","spot":true,"gpu":"L4","gpu_count":1,"price_per_hour":0.41,"currency":"USD","ssh_user":"ubuntu","ssh_host":"203.0.113.7","ssh_port":"22"}`,
		8: `{"id":8,"name":"train","status":"FAILED","fail_code":"no_spot_capacity","fail_reason":"AWS had no Spot L4 free.","created_at":"2026-12-23T09:00:00.000Z","closed_at":"2026-12-23T09:00:20.000Z","provider":"aws","spot":false}`,
		9: `{"id":9,"status":"ACTIVE","price_per_hour":0.36,"currency":"AKT"}`,
	}
	all, err := stdoutOf(t, func() error { return lsCmd([]string{"--all", "--json"}) })
	if err != nil || all != "["+want[7]+","+want[8]+","+want[9]+"]\n" {
		t.Errorf("ls --all --json: %v\n%s", err, all)
	}
	live, err := stdoutOf(t, func() error { return lsCmd([]string{"--json"}) })
	if err != nil || live != "["+want[7]+","+want[9]+"]\n" {
		t.Errorf("ls --json: %v\n%s", err, live)
	}
	for id, w := range want {
		got, err := stdoutOf(t, func() error { return status([]string{fmt.Sprint(id), "--json", "--show-secrets"}) })
		if err != nil || got != w+"\n" {
			t.Errorf("status %d --json: %v\n%s", id, err, got)
		}
	}
	if strings.Contains(all, "hunter2") {
		t.Error("a credential reached JSON output")
	}
}

func TestJSONEmptyListAndReadFailure(t *testing.T) {
	jsonServer(t, 0)
	if got, err := stdoutOf(t, func() error { return lsCmd([]string{"--json"}) }); err != nil || got != "[]\n" {
		t.Errorf("none: %q, %v", got, err)
	}
	jsonServer(t, http.StatusInternalServerError)
	if got, err := stdoutOf(t, func() error { return lsCmd([]string{"--all", "--json"}) }); err == nil || got != "" {
		t.Errorf("a failed list must print nothing and fail: %q, %v", got, err)
	}
	if got, err := stdoutOf(t, func() error { return status([]string{"404", "--json"}) }); err == nil || got != "" {
		t.Errorf("a failed status must print nothing and fail: %q, %v", got, err)
	}
}
