package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Aquanodeio/aq/internal/config"
)

// TestJobLogsResolvesTheJobsOneRunAutomatically: `aq job logs <job>` takes a
// single positional now — a job is 1:1 with its Run under the jobs-are-jobs
// contract — so the run id must be
// resolved via ListRuns rather than typed as a second argument.
func TestJobLogsResolvesTheJobsOneRunAutomatically(t *testing.T) {
	var hitLogs bool
	mux := http.NewServeMux()
	mux.HandleFunc("/jobs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "job-1", "name": "myjob"}})
	})
	mux.HandleFunc("/jobs/job-1/runs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "run-1", "status": "succeeded"}})
	})
	mux.HandleFunc("/jobs/job-1/runs/run-1/logs", func(w http.ResponseWriter, r *http.Request) {
		hitLogs = true
		writeData(w, map[string]any{"chunk": "hi\n", "nextOffset": 3, "size": 3, "truncated": false, "source": "archived"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	detachedSandbox(t)
	if err := config.Save(&config.Credential{Token: "t", TeamID: "team-1", APIURL: srv.URL}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}

	if err := jobLogs([]string{"myjob"}); err != nil {
		t.Fatalf("jobLogs: %v", err)
	}
	if !hitLogs {
		t.Fatal("want the resolved run's log endpoint hit")
	}
}

// TestJobLogsRejectsTwoPositionals: the old `<job> <run-id>` two-argument
// form is gone, not merely optional — a stray second argument must be
// refused with the new usage line, never silently ignored.
func TestJobLogsRejectsTwoPositionals(t *testing.T) {
	err := jobLogs([]string{"myjob", "run-1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "usage: aq job logs <job>") {
		t.Fatalf("error should print the new one-positional usage, got: %v", err)
	}
}

// TestJobCancelResolvesTheJobsOneRunAutomatically mirrors the logs test
// above for `aq job cancel <job>`.
func TestJobCancelResolvesTheJobsOneRunAutomatically(t *testing.T) {
	var cancelledRunID string
	mux := http.NewServeMux()
	mux.HandleFunc("/jobs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "job-1", "name": "myjob"}})
	})
	mux.HandleFunc("/jobs/job-1/runs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "run-1", "status": "running"}})
	})
	mux.HandleFunc("/jobs/job-1/runs/run-1/cancel", func(w http.ResponseWriter, r *http.Request) {
		cancelledRunID = "run-1"
		writeData(w, map[string]any{"id": "run-1", "status": "cancelled"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	detachedSandbox(t)
	if err := config.Save(&config.Credential{Token: "t", TeamID: "team-1", APIURL: srv.URL}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}

	if err := jobCancel([]string{"myjob"}); err != nil {
		t.Fatalf("jobCancel: %v", err)
	}
	if cancelledRunID != "run-1" {
		t.Fatalf("want run-1 cancelled, got %q", cancelledRunID)
	}
}

// TestJobCancelRejectsARunIDArgument: the old `<job> <run-id>` form is gone.
func TestJobCancelRejectsARunIDArgument(t *testing.T) {
	err := jobCancel([]string{"myjob", "run-1"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "usage: aq job cancel <job>") {
		t.Fatalf("error should print the new one-positional usage, got: %v", err)
	}
}

// A finished run's log comes back from the server as a POINTER (source
// archived, a size, a logRef) with an empty chunk, the wire shape prod
// sends. `aq job logs` must print the archived bytes, not exit 0 having
// printed nothing.
func TestJobLogsPrintsAnArchivedLog(t *testing.T) {
	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/jobs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "job-1", "name": "myjob"}})
	})
	mux.HandleFunc("/jobs/job-1/runs/run-1/logs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, map[string]any{"chunk": "", "nextOffset": 0, "size": 12, "truncated": false, "final": true,
			"attemptOrdinal": 1, "source": "archived", "logRef": "runs/7/run-1/log"})
	})
	mux.HandleFunc("/jobs/job-1/runs/run-1/artifacts/download", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("key"); got != "log" {
			t.Errorf("artifact key = %q, want \"log\"", got)
		}
		writeData(w, map[string]any{"url": srvURL + "/blob/log", "expiresAt": "2026-10-18T00:00:00Z", "attemptOrdinal": 1})
	})
	mux.HandleFunc("/blob/log", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("archived ok\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	err := runJobLogs(jobLogsOptions{
		cred:   &config.Credential{Token: "t", TeamID: "team-1", APIURL: srv.URL},
		jobRef: "myjob",
		runID:  "run-1",
		out:    out,
		errOut: errOut,
	})
	if err != nil {
		t.Fatalf("runJobLogs: %v", err)
	}
	if out.String() != "archived ok\n" {
		t.Fatalf("stdout = %q, want the archived log; stderr: %s", out.String(), errOut.String())
	}
}

// Flags work on either side of the job id. The stdlib parser stops at the first
// positional, so `aq job logs myjob -f` used to end in a usage error.
func TestJobLogsTakesFlagsBeforeOrAfterTheJob(t *testing.T) {
	var gotAttempt string
	mux := http.NewServeMux()
	mux.HandleFunc("/jobs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "job-1", "name": "myjob"}})
	})
	mux.HandleFunc("/jobs/job-1/runs", func(w http.ResponseWriter, r *http.Request) {
		writeData(w, []map[string]any{{"id": "run-1", "status": "succeeded"}})
	})
	mux.HandleFunc("/jobs/job-1/runs/run-1/logs", func(w http.ResponseWriter, r *http.Request) {
		gotAttempt = r.URL.Query().Get("attempt")
		writeData(w, map[string]any{"chunk": "hi\n", "nextOffset": 3, "size": 3, "source": "archived"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	detachedSandbox(t)
	if err := config.Save(&config.Credential{Token: "t", TeamID: "team-1", APIURL: srv.URL}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}

	for _, args := range [][]string{
		{"-f", "--attempt", "2", "myjob"},
		{"myjob", "-f", "--attempt", "2"},
	} {
		gotAttempt = ""
		if err := jobLogs(args); err != nil {
			t.Fatalf("jobLogs(%v): %v", args, err)
		}
		if gotAttempt != "2" {
			t.Errorf("jobLogs(%v): attempt sent = %q, want 2", args, gotAttempt)
		}
	}
}
