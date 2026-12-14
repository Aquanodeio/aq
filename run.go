package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Aquanodeio/aq/internal/api"
)

// `aq run` is the front door of the Run flow (Run spec 3.4): point at code,
// get results on the cheapest fitting GPU across your connected providers.
//
//	aq run [--gpu <size|model>] [--out DIR] -- <cmd>   this folder, uploaded
//	aq run --git <url> [--ref <ref>] -- <cmd>          a git repo
//
// The old push-and-ssh behaviour of this verb lives on as `aq exec`.
const runUsageHint = "usage: aq run [--gpu <size|model>] [--out DIR] [--git <url> | --ref <ref>] -- <command...>"

// runCmd parses `aq run [--gpu ...] [--out DIR] [--git URL] -- <command…>`.
//
// One command for the whole loop from a folder: pack respecting
// .gitignore/.aqignore, refuse secret-looking filenames, upload through the
// team Uploads flow, create the job, stream the build and run log, then
// download the outputs into --out (default ./aq-out/<runId>).
func runCmd(args []string) error {
	head, command := splitRemoteCommand(args)

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	gpu := fs.String("gpu", "", "GPU size (e.g. 24GB, 48GB, 80GB — every model carrying exactly that much VRAM) or an exact model name as shown by `aq gpus` (default: any model, cheapest wins)")
	outDir := fs.String("out", "", "directory the run's outputs are downloaded into (default: ./aq-out/<runId>)")
	gitURL := fs.String("git", "", "a public https git repo URL to clone instead of uploading this folder; a private repo needs a team secret named in --secret")
	ref := fs.String("ref", "", "git ref to check out with --git (default: the repo's default branch)")
	var secrets stringList
	fs.Var(&secrets, "secret", "name of a `type: env` team secret (`aq secret set --type env`) to inject into this run (repeatable); a private --git repo names its credential secret here")
	name := fs.String("name", "", "run name (default: the folder or repo name)")
	includeSecretFiles := fs.Bool("include-secret-files", false, "also upload files named like secrets (.env, private keys, *.pem); they are refused by name without it")

	positional, err := parseInterspersed(fs, head)
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		return fmt.Errorf("aq run takes no target: it creates a new run from this folder (or --git <url>). To run a command on a box you already rent, use `aq exec <box> -- <cmd>`")
	}
	if len(command) == 0 {
		return fmt.Errorf("a command is required. %s", runUsageHint)
	}
	git := strings.TrimSpace(*gitURL)
	if strings.TrimSpace(*ref) != "" && git == "" {
		return fmt.Errorf("--ref only applies to --git. %s", runUsageHint)
	}

	cred, err := requireLogin()
	if err != nil {
		return err
	}

	client := newControlClient(cred)

	// GPU selection: a size expands through the feed's memory (table as fallback), a model name
	// GPU selection: a size expands through the feed's memory (table as fallback), a model name
	// passes through exactly, nothing given means any model (cheapest wins).
	// The size table is cross-checked against the live model universe so a
	// feed model the table lacks is a named refusal, never a silent gap.
	var gpuModels []string
	gpuArg := strings.TrimSpace(*gpu)
	if gpuArg != "" {
		if size, isSize := parseGPUSize(gpuArg); isSize {
			avail, err := client.HardwareAvailability(defaultRunDiskGB)
			if err != nil {
				return fmt.Errorf("could not fetch the marketplace model universe: %w", err)
			}
			if err := checkGPUModelUniverse(avail.Models); err != nil {
				return err
			}
			gpuModels, err = gpuModelsForSize(size, avail.Models)
			if err != nil {
				return err
			}
		} else {
			gpuModels = []string{gpuArg}
		}
	}

	// Source: a git repo, or this folder packed and uploaded. Packing is
	// local and free; the upload only happens once the pack passed the
	// secret and size refusals.
	var uploadID string
	if git == "" {
		id, packErr := packAndUpload(client, ".", *includeSecretFiles, os.Stdout, os.Stderr)
		if packErr != nil {
			return packErr
		}
		uploadID = id
	}

	// A run takes minutes, not seconds: say so before anything bills, and
	// let the streamed log carry the honest progress.
	fmt.Fprintln(os.Stderr, "→ Creating the run. A run takes minutes: the box boots, your dependencies build or restore from cache, then your command runs. The log below shows each step.")

	opts := jobRunOptions{
		cred:               cred,
		git:                gitSource(git, strings.TrimSpace(*ref)),
		uploadID:           uploadID,
		includeSecretFiles: *includeSecretFiles,
		argv:               command,
		outputPath:         defaultRunOutputPath,
		gpuModels:          gpuModels,
		gpuCount:           1,
		diskGB:             defaultRunDiskGB,
		name:               strings.TrimSpace(*name),
		secrets:            []string(secrets),
		pullOnSuccess:      true,
		pullDir:            strings.TrimSpace(*outDir),
		out:                os.Stdout,
		errOut:             os.Stderr,
	}
	if opts.name == "" {
		if git != "" {
			opts.name = gitDerivedName(git)
		} else {
			opts.name = filepath.Base(mustAbs("."))
		}
	}
	return runJobRun(opts)
}

const (
	// defaultRunDiskGB is the disk a run asks for when nothing was said.
	defaultRunDiskGB = 100
	// defaultRunOutputPath mirrors contract A: git/upload sources default
	// their output path to /workspace/outputs.
	defaultRunOutputPath = "/workspace/outputs"
)

// mustAbs resolves a path or panics; it is only ever called with "." which
// cannot fail outside of a deleted working directory.
func mustAbs(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// packAndUpload is the shared folder pipeline of `aq run` and
// `aq job run --upload DIR`: pack (refusing secret filenames unless waived
// and anything over RUN_UPLOAD_MAX_BYTES), then POST /uploads, PUT every
// presigned part, POST complete. Returns the ready upload's id.
func packAndUpload(client *api.Client, dir string, includeSecretFiles bool, out, errOut io.Writer) (string, error) {
	packed, err := packFolder(dir, includeSecretFiles)
	if err != nil {
		return "", err
	}
	defer os.Remove(packed.Tarball)
	if packed.SkippedNonRegular > 0 {
		fmt.Fprintf(errOut, "⚠ skipped %d non-regular file(s) (symlinks and special files are never packed)\n", packed.SkippedNonRegular)
	}
	fmt.Fprintf(errOut, "→ Packed %d file(s) (%s)\n", len(packed.Files), formatBytes(packed.SizeBytes))

	started, err := client.StartUpload(api.StartUploadRequest{
		Filename:    runUploadFilename,
		SizeBytes:   packed.SizeBytes,
		ContentType: runUploadContentType,
		Purpose:     "run",
	})
	if err != nil {
		return "", fmt.Errorf("could not open the upload: %w", err)
	}
	if len(started.Parts) == 0 {
		return "", fmt.Errorf("the server returned no presigned upload parts for %s", started.UploadID)
	}
	parts, err := putUploadParts(client, packed.Tarball, packed.SizeBytes, started)
	if err != nil {
		return "", err
	}
	done, err := client.CompleteUpload(started.UploadID, api.CompleteUploadRequest{Parts: parts})
	if err != nil {
		return "", fmt.Errorf("could not complete the upload: %w", err)
	}
	fmt.Fprintf(errOut, "✓ Uploaded %s (upload %s)\n", formatBytes(done.SizeBytes), done.UploadID)
	return done.UploadID, nil
}

// putUploadParts sends the tarball to storage one presigned part at a time,
// each part sized exactly as the server presigned it, and returns the
// collected ETags in part order; a failed part aborts before any job is
// created.
func putUploadParts(client *api.Client, tarball string, size int64, started *api.StartedUpload) ([]api.UploadedPart, error) {
	f, err := os.Open(tarball)
	if err != nil {
		return nil, fmt.Errorf("could not read the packed tarball: %w", err)
	}
	defer f.Close()
	parts := make([]api.UploadedPart, 0, len(started.Parts))
	for i, p := range started.Parts {
		offset := int64(i) * started.PartSize
		end := offset + started.PartSize
		if end > size {
			end = size
		}
		if offset >= end {
			return nil, fmt.Errorf("upload part %d starts past the end of the tarball: the server's part split (%d bytes x %d parts) does not match the tarball size", p.PartNumber, started.PartSize, len(started.Parts))
		}
		etag, err := client.PutUploadPart(context.Background(), p.URL, io.NewSectionReader(f, offset, end-offset), end-offset)
		if err != nil {
			return nil, fmt.Errorf("upload part %d/%d failed: %w", i+1, len(started.Parts), err)
		}
		parts = append(parts, api.UploadedPart{PartNumber: p.PartNumber, ETag: etag})
	}
	return parts, nil
}
