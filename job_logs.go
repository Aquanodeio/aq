package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
	"github.com/Aquanodeio/aq/internal/config"
)

// `aq job logs <job> [-f]` — tail a job's run's log. A job is 1:1 with its
// one Run now (jobs-are-jobs spec),
// so the run id is resolved automatically rather than typed.
//
// Byte-offset paging, advancing by the offset the SERVER returns rather than by
// the length of what we printed. A capped read would otherwise make the
// follower skip bytes it never saw, and a log with a silent hole in it is worse
// than a slow one.

type jobLogsOptions struct {
	cred    *config.Credential
	jobRef  string
	runID   string
	follow  bool
	attempt int
	out     io.Writer
	errOut  io.Writer

	client   func(cred *config.Credential) *api.Client
	sleep    func(time.Duration)
	httpGet  func(string) (*http.Response, error)
	maxPolls int // 0 = unlimited; tests bound it
}

func jobLogs(args []string) error {
	fs := flag.NewFlagSet("job logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	follow := fs.Bool("f", false, "keep printing as the run writes more")
	followLong := fs.Bool("follow", false, "keep printing as the run writes more")
	attempt := fs.Int("attempt", 0, "which attempt's log (default: the latest)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("aq job logs: %w", err)
	}
	rest := fs.Args()
	if len(rest) != 1 || rest[0] == "" {
		return errors.New("usage: aq job logs <job> [-f] [--attempt N]")
	}

	cred, err := requireLogin()
	if err != nil {
		return err
	}
	client := newControlClient(cred)
	jobID, err := resolveJobID(client, rest[0])
	if err != nil {
		return err
	}
	runID, err := latestRunID(client, jobID)
	if err != nil {
		return err
	}
	return runJobLogsFollow(jobLogsOptions{
		cred:    cred,
		jobRef:  jobID,
		runID:   runID,
		follow:  *follow || *followLong,
		attempt: *attempt,
		out:     os.Stdout,
		errOut:  os.Stderr,
	})
}

func runJobLogs(opts jobLogsOptions) error {
	out := opts.out
	if out == nil {
		out = os.Stdout
	}
	errOut := opts.errOut
	if errOut == nil {
		errOut = os.Stderr
	}
	newClient := opts.client
	if newClient == nil {
		newClient = newControlClient
	}
	sleep := opts.sleep
	if sleep == nil {
		sleep = time.Sleep
	}

	client := newClient(opts.cred)
	jobID, err := resolveJobID(client, opts.jobRef)
	if err != nil {
		return err
	}

	var offset int64
	var warnedUnreachable bool
	var warnedTruncated bool
	var warnedStarting bool
	for polls := 0; ; polls++ {
		chunk, err := client.GetRunLogs(jobID, opts.runID, offset, opts.attempt)
		if err != nil {
			return fmt.Errorf("aq job logs: %w", err)
		}

		if chunk.Chunk != "" {
			fmt.Fprint(out, chunk.Chunk)
			offset = chunk.NextOffset
		}

		// A finished attempt's log lives in object storage, and the server
		// answers with WHERE (`source: archived`, a size, a logRef) and no
		// bytes, by design: payloads never transit the orchestrator. Printing
		// only `chunk` therefore showed nothing for every finished run while
		// exiting 0, which reads as "the log is empty". Fetch it the same way
		// `aq job pull` does, through the artifact key "log" (never logRef,
		// which the download validator does not accept).
		if offset == 0 && chunk.Chunk == "" && chunk.Source == "archived" && chunk.Size > 0 && opts.attempt == 0 {
			if err := printArchivedLog(client, jobID, opts.runID, opts.httpGet, out); err != nil {
				fmt.Fprintf(errOut, "aq: this run's log is archived but could not be fetched (%v); try `aq job pull %s`\n", err, opts.jobRef)
			}
			return nil
		}

		// Said ONCE, to stderr, and never as an empty log. "We could not read
		// it" and "there is nothing to read" are different facts, and printing
		// nothing would silently assert the second.
		if chunk.Source == "unreachable" && !warnedUnreachable {
			fmt.Fprintln(errOut, unreachableCantReach)
			warnedUnreachable = true
		}
		// `starting` is the box ANSWERING that it does not know the run yet:
		// not a could-not-look, so it gets its own line, also once.
		if chunk.Source == "starting" && !warnedStarting {
			fmt.Fprintln(errOut, unreachableStarting)
			warnedStarting = true
		}
		// Also said ONCE. `truncated` is a LIVE, per-read flag on the box
		// (it stays true for every remaining poll of a rotated log, not
		// just the poll that crossed the rollover), so printing it
		// unguarded would interleave this line into the log every 2s for
		// the rest of the run.
		if chunk.Truncated && !warnedTruncated {
			fmt.Fprintln(errOut, "aq: this log got long enough that its oldest output was dropped; you are seeing the retained tail")
			warnedTruncated = true
		}

		if !opts.follow {
			return nil
		}
		if chunk.Source == "archived" || chunk.Source == "box_gone" {
			// Nothing further will ever be written. Following forever here
			// would look like a hang.
			return nil
		}
		if opts.maxPolls > 0 && polls+1 >= opts.maxPolls {
			return nil
		}
		sleep(2 * time.Second)
	}
}

// `aq job cancel <job>` — stop a job's one Run. A job is 1:1 with its Run
// now, so the run id is resolved automatically rather than typed.
func jobCancel(args []string) error {
	fs := flag.NewFlagSet("job cancel", flag.ContinueOnError)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 || positional[0] == "" {
		return errors.New("usage: aq job cancel <job>")
	}
	cred, err := requireLogin()
	if err != nil {
		return err
	}
	client := newControlClient(cred)
	jobID, err := resolveJobID(client, positional[0])
	if err != nil {
		return err
	}
	runID, err := latestRunID(client, jobID)
	if err != nil {
		return err
	}
	run, err := client.CancelRun(jobID, runID)
	if err != nil {
		return fmt.Errorf("aq job cancel: %w", err)
	}
	// A batch job has no idle timeout and no warm/minInstances concept at
	// all -- those only exist on the service (endpoint) shape. Under the
	// jobs-are-jobs spec a batch job is 1:1 with its one Run, so its box is
	// a RUN-level resource: cancelling the run makes it terminal, and the
	// box comes down right after, once its outputs and log finish
	// uploading (jobs-are-jobs spec, "the box is released" section).
	fmt.Fprintf(os.Stdout, "cancelling %s; its box is released once the run's outputs and log finish uploading\n", run.ID)
	return nil
}

// printArchivedLog streams a finished run's archived log object to out,
// minting a short-lived download URL for its artifact key first.
func printArchivedLog(client *api.Client, jobID, runID string, httpGet func(string) (*http.Response, error), out io.Writer) error {
	if httpGet == nil {
		httpGet = http.Get
	}
	dl, err := client.DownloadRunArtifactURL(jobID, runID, "log")
	if err != nil {
		return err
	}
	resp, err := httpGet(dl.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}
