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

//go:embed faq.py
var faqScript string

// faqCopyEntry 是 Portal 预热后随请求下发的 FAQ 英文副本条目。index 关联原资料
// 条目，answer 与原答逐行对应链接。
type faqCopyEntry struct {
	Index     int      `json:"index"`
	Questions []string `json:"questions"`
	Answer    string   `json:"answer"`
}

type turn struct {
	History [][2]string `json:"history"`
	Prompt  string      `json:"prompt"`
	// SourcePrompt 只用于 FAQ 核对，不进入对话、记忆或候选。
	SourcePrompt string `json:"source_prompt,omitempty"`
	// FAQEnglish 只用于形成译问候选；原问始终查原资料。
	FAQEnglish []faqCopyEntry `json:"faq_english,omitempty"`
	Seed       *int64         `json:"seed,omitempty"`
	FAQ        bool           `json:"faq,omitempty"`
	Experiment bool           `json:"experiment,omitempty"`
}

var errBusy = errors.New("PyBot is busy. Try again later.")

// One in-flight exchange per process. A timed-out pipe cannot be reused:
// a late response would be delivered to the next caller.
type worker struct {
	python string
	faq    []faqEntry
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
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	return w.startProcess(ctx)
}

func (w *worker) startProcess(ctx context.Context) error {
	cmd := exec.Command(w.python, "-I", "-u", "-X", "utf8", "-c", faqScript+"\n"+workerScript)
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
	return w.exchange(ctx, func() error {
		if err := w.send.Encode(w.faq); err != nil {
			return fmt.Errorf("send PyBot FAQ: %w", err)
		}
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

func (w *worker) acquire(ctx context.Context) (func(), error) {
	select {
	case w.slots <- struct{}{}:
	default:
		return nil, errBusy
	}
	select {
	case w.lock <- struct{}{}:
		return func() { <-w.lock; <-w.slots }, nil
	case <-ctx.Done():
		<-w.slots
		return nil, ctx.Err()
	}
}

func (w *worker) runTurn(ctx context.Context, input turn) (turnResult, error) {
	var result turnResult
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
	return result, err
}

func (w *worker) reply(ctx context.Context, input turn) (turnResult, error) {
	release, err := w.acquire(ctx)
	if err != nil {
		return turnResult{}, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return turnResult{}, err
	}
	if w.cmd == nil {
		if err := w.start(ctx); err != nil {
			return turnResult{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return w.runTurn(ctx, input)
}
