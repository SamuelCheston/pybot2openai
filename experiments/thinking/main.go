// Offline paired probe. Run from the pybot2openai root. No production imports.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Every probe starts from independent memory. Only synthetic prompts are used.
const probe = `
import sys, json, random
out, sys.stdout = sys.stdout, sys.stderr
from bot import runtime
print(json.dumps(len(runtime._HANDLERS)), file=out, flush=True)
for line in sys.stdin:
    prompt, seed = json.loads(line)
    random.seed(seed)
    result = runtime.turn(prompt, {})
    print(json.dumps(result), file=out, flush=True)
`

type Candidate struct {
	Module   string
	Priority float64
	Reply    string
}
type Round struct {
	Prompt     string
	Seed       int
	Module     string
	Reply      string
	Candidates []Candidate
	Millis     int64
}
type Trial struct {
	Group, Prompt string
	Repeat, Split []Round
}

var cases = [][2]string{
	{"high", "Hello"},
	{"high", "你好"},
	{"high", "How are you?"},
	{"high", "谢谢"},
	{"high", "Hello! How are you?"},
	{"high", "你好！谢谢"},
	{"high", "Good morning! Thank you"},
	{"high", "晚安！再见"},
	{"offline", "Tell me a joke"},
	{"offline", "What is 2+2?"},
	{"offline", "What is 2+2? What is 7+5?"},
	{"offline", "What is 9-3? What is 6*7?"},
	{"offline", "2+2等于几？7+5等于几？"},
	{"offline", "Hello! What is 2+2?"},
	{"offline", "你好！今天服务器还能进吗？"},
	{"offline", "Why is the server offline?"},
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ".venv/bin/python", "-I", "-u", "-c", probe)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	check(err)
	out, err := cmd.StdoutPipe()
	check(err)
	check(cmd.Start())
	enc, dec := json.NewEncoder(in), json.NewDecoder(out)
	var n int
	check(dec.Decode(&n))
	fmt.Fprintln(os.Stderr, "handlers", n)
	run := func(p string, s int) Round {
		t := time.Now()
		check(enc.Encode([]any{p, s}))
		r := Round{Prompt: p, Seed: s}
		check(dec.Decode(&r))
		r.Millis = time.Since(t).Milliseconds()
		return r
	}
	output := json.NewEncoder(os.Stdout)
	for _, c := range cases {
		t := Trial{Group: c[0], Prompt: c[1]}
		for s := 0; s < 3; s++ {
			t.Repeat = append(t.Repeat, run(t.Prompt, s))
		}
		// Keep terminal punctuation. Split exactly two independent clauses for inspection.
		pieces := strings.FieldsFunc(strings.NewReplacer("!", "!\n", "！", "！\n", "?", "?\n", "？", "？\n").Replace(t.Prompt), func(r rune) bool { return r == '\n' })
		if len(pieces) == 2 {
			for _, p := range pieces {
				t.Split = append(t.Split, run(strings.TrimSpace(p), 0))
			}
		}
		check(output.Encode(t))
		fmt.Fprintln(os.Stderr, t.Prompt, t.Repeat[0].Reply)
	}
	check(in.Close())
	check(cmd.Wait())
}
