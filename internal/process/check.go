package process

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

type cappedWriter struct {
	bytes.Buffer
	limit int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if w.Len() < w.limit {
		remaining := w.limit - w.Len()
		if len(p) > remaining {
			p = p[:remaining]
		}
		w.Buffer.Write(p)
	}
	return n, nil
}

// CheckCommand runs a local CLI capability or version check with bounded output and time.
func CheckCommand(ctx context.Context, env []string, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.Command(program, args...)
	cmd.Env = env
	b := &cappedWriter{limit: 4096}
	cmd.Stdout = b
	cmd.Stderr = b
	if err := Run(ctx, cmd); err != nil {
		if errors.Is(err, ErrUnconfirmed) {
			return "", errors.New("CLI check process termination unconfirmed; inspect the configured executable")
		}
		return "", errors.New("executable failed its local check")
	}
	return strings.TrimSpace(b.String()), nil
}
