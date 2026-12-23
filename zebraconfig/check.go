package zebraconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// CheckOptions say which zebra-rs checks a document, and on what schema.
type CheckOptions struct {
	// Binary is the zebra-rs executable; "" looks for zebra-rs on PATH.
	Binary string
	// YangPath is passed as --yang-path; "" lets zebra-rs find its
	// installed schemas.
	YangPath string
	// Features are passed as --feature each.
	Features []string
}

// CheckProblem is one problem zebra-rs found in a document.
type CheckProblem struct {
	// Line in the document, when zebra-rs knows it.
	Line *int `json:"line"`
	// Command is the `set …` line zebra-rs refused, when it refused one.
	Command *string `json:"command"`
	Message string  `json:"message"`
}

func (p CheckProblem) String() string {
	if p.Line != nil {
		return fmt.Sprintf("line %d: %s", *p.Line, p.Message)
	}
	return p.Message
}

// CheckError is a document zebra-rs would not commit.
type CheckError struct {
	Problems []CheckProblem
}

func (e *CheckError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.String()
	}
	return "zebra-rs refuses the configuration:\n" + strings.Join(parts, "\n")
}

// Check asks zebra-rs whether it would commit c (`zebra-rs
// --check-config`): the authoritative answer, which Validate
// approximates without the binary. Nothing is started; zebra-rs reads
// the schema and exits. It returns nil, a *CheckError, or the error
// that kept zebra-rs from checking.
func (c *Config) Check(ctx context.Context, opts *CheckOptions) error {
	doc, err := c.ToYAML()
	if err != nil {
		return err
	}
	return CheckDocument(ctx, doc, opts)
}

// CheckDocument asks zebra-rs whether it would commit doc, a config
// document in any format zebra-rs reads (YAML, JSON, CLI, set/delete).
func CheckDocument(ctx context.Context, doc []byte, opts *CheckOptions) error {
	if opts == nil {
		opts = &CheckOptions{}
	}
	bin := opts.Binary
	if bin == "" {
		bin = "zebra-rs"
	}
	args := []string{}
	if opts.YangPath != "" {
		args = append(args, "--yang-path", opts.YangPath)
	}
	for _, f := range opts.Features {
		args = append(args, "--feature", f)
	}
	args = append(args, "--check-config", "-", "--check-format", "json")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(doc)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var exit *exec.ExitError
	if runErr != nil && !(errors.As(runErr, &exit) && exit.ExitCode() == 1) {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("zebra-rs --check-config: %w", runErr)
		}
		return fmt.Errorf("zebra-rs --check-config: %w: %s", runErr, msg)
	}
	var report struct {
		Valid    bool           `json:"valid"`
		Problems []CheckProblem `json:"problems"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return fmt.Errorf("zebra-rs --check-config: unreadable report: %w", err)
	}
	if report.Valid {
		return nil
	}
	return &CheckError{Problems: report.Problems}
}
