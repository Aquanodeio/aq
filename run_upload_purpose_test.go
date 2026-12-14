package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Aquanodeio/aq/internal/api"
)

// TestPackAndUploadSendsRunPurpose pins the wire of the real `aq run` folder
// upload: POST /uploads carries purpose "run", so the 2 GiB Run cap binds at
// create instead of only at POST /jobs.
func TestPackAndUploadSendsRunPurpose(t *testing.T) {
	var startBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/uploads" {
			_ = json.NewDecoder(r.Body).Decode(&startBody)
			// No parts: packAndUpload stops right after the start call.
			w.Write([]byte(`{"success":true,"data":{"uploadId":"u","partSize":1,"parts":[]}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte("print(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	client := api.NewAuthed(srv.URL, "aq_sk_test", "team-1")
	var out, errOut bytes.Buffer
	_, _ = packAndUpload(client, dir, false, &out, &errOut)
	if startBody["purpose"] != "run" {
		t.Fatalf("POST /uploads body must carry purpose=run, got %v", startBody)
	}
}
