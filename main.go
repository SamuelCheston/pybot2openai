package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Release builds may bundle a FAQ next to the binary. An explicit file takes
// precedence for installations that maintain their own answers.
var releaseFAQ = ""

func main() {
	host := flag.String("host", "127.0.0.1", "HTTP listen host")
	port := flag.Int("port", 2801, "HTTP listen port")
	var allowedHosts []string
	flag.Func("allow-host", "additional HTTP hostname or IP to accept (repeatable)", func(value string) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return errors.New("allowed host cannot be empty")
		}
		allowedHosts = append(allowedHosts, strings.ToLower(value))
		return nil
	})
	flag.Parse()
	faqPath := strings.TrimSpace(os.Getenv("PYBOT_FAQ_FILE"))
	if faqPath == "" && releaseFAQ != "" {
		binary, err := os.Executable()
		if err != nil {
			log.Fatal(err)
		}
		faqPath = filepath.Join(filepath.Dir(binary), releaseFAQ)
	}
	faq, err := loadFAQ(faqPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := run(*host, *port, faq, allowedHosts); err != nil {
		log.Fatal(err)
	}
}

func run(host string, port int, faq []faqEntry, allowedHosts []string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer listener.Close()
	python := ".venv/bin/python"
	if _, err := os.Stat(python); os.IsNotExist(err) {
		sync := exec.CommandContext(ctx, "uv", "sync", "--locked", "--no-dev")
		sync.Stdout, sync.Stderr = os.Stderr, os.Stderr
		if err := sync.Run(); err != nil {
			return fmt.Errorf("install uv and run uv sync --locked: %w", err)
		}
	}
	w := newWorker(python)
	w.faq = faq
	defer w.close()
	if err := w.startProcess(ctx); err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           routerWithHybrid(w.reply, w.experiment, w.hybrid, allowedHosts...),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	log.Printf("PyBot ready at http://%s/v1", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, release := context.WithTimeout(context.Background(), 5*time.Second)
		defer release()
		return srv.Shutdown(shutdown)
	}
}
