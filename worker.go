package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

//go:embed worker.py
var workerScript string

type turn struct {
	History [][2]string `json:"history"`
	Prompt  string      `json:"prompt"`
	Seed    *int64      `json:"seed,omitempty"`
}

var errBusy = errors.New("PyBot is busy. Try again later.")

// One in-flight exchange per process. A timed-out pipe cannot be reused:
// a late response would be delivered to the next caller.
type worker struct {
	python string
	slots  chan struct{}
	lock   chan struct{}
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	send   *json.Encoder
	recv   *json.Decoder
}

func newWorker(python string) *worker {
	return &worker{python: python, slots: make(chan struct{}, 8), lock: make(chan struct{}, 1)}
}

func (w *worker) stop() {
	if w.cmd == nil {
		return
	}
	w.stdin.Close()
	w.cmd.Process.Kill()
	w.cmd.Wait()
	w.cmd = nil
}

func (w *worker) close() {
	w.lock <- struct{}{}
	defer func() { <-w.lock }()
	w.stop()
}

func (w *worker) start(ctx context.Context) error {
	cmd := exec.Command(w.python, "-I", "-u", "-X", "utf8", "-c", workerScript)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	w.cmd, w.stdin, w.send, w.recv = cmd, in, json.NewEncoder(in), json.NewDecoder(out)
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	return w.exchange(ctx, func() error {
		var status struct{ Ready bool }
		if err := w.recv.Decode(&status); err != nil {
			return fmt.Errorf("PyBot initialization: %w", err)
		}
		if !status.Ready {
			return errors.New("unexpected PyBot handshake")
		}
		return nil
	})
}

func (w *worker) exchange(ctx context.Context, f func() error) error {
	process := w.cmd.Process
	stop := context.AfterFunc(ctx, func() { process.Kill() })
	err := f()
	if !stop() {
		err = ctx.Err()
	}
	if err != nil {
		w.stop()
	}
	return err
}

func (w *worker) reply(ctx context.Context, input turn) (string, error) {
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	default:
		return "", errBusy
	}
	select {
	case w.lock <- struct{}{}:
		defer func() { <-w.lock }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if w.cmd == nil {
		if err := w.start(ctx); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var result struct{ Reply string }
	err := w.exchange(ctx, func() error {
		if err := w.send.Encode(input); err != nil {
			return err
		}
		if err := w.recv.Decode(&result); err != nil {
			return err
		}
		if result.Reply == "" {
			return errors.New("empty PyBot response")
		}
		return nil
	})
	return result.Reply, err
}
