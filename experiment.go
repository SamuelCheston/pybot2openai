package main

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type turnCandidate struct {
	Module   string
	Priority float64
	Reply    string
}

// faqTrace 记录采纳的来源条目与行号；整条答案的行号为 nil。
type faqTrace struct {
	Entry int  `json:"entry"`
	Line  *int `json:"line"`
}

// memoryState 是 Go 与 worker 之间的内部诊断，不进入 HTTP 契约。
type memoryState struct {
	Restored int  `json:"restored"`
	Replayed int  `json:"replayed"`
	Hit      bool `json:"hit"`
}

type turnResult struct {
	Reply      string
	Module     string
	Candidates []turnCandidate
	// SourceFAQ 是原问在同一份 FAQ 数据上的结果。
	SourceFAQ      string      `json:"source_faq"`
	FAQTrace       []faqTrace  `json:"faq_trace"`
	SourceFAQTrace []faqTrace  `json:"source_faq_trace"`
	FAQVerified    bool        `json:"faq_verified"`
	Memory         memoryState `json:"memory"`
}

type experimentRound struct {
	Number     int      `json:"round"`
	Reply      string   `json:"reply"`
	Candidates []string `json:"candidates"`
	Selected   int      `json:"selected"`
	Debug      []gin.H  `json:"debug,omitempty"`
}

type generateExperiment func(context.Context, turn, int, bool, func(string, any)) (string, error)

func experimentRounds(model string) int {
	switch model {
	case "pybot":
		return 1
	case "pybot-thinking":
		return 3
	case "pybot-deep-thinking":
		return 8
	default:
		return 0
	}
}

var experimentClauses = regexp.MustCompile(`[。！？；;!?\n]+[ \t]*|(?i)\s+(?:and then|and also|then)\s+`)

func (w *worker) experiment(ctx context.Context, input turn, limit int, debug bool, emit func(string, any)) (string, error) {
	start := time.Now()
	phase := func(stage string, round int) {
		if debug {
			emit("pybot_debug", gin.H{"kind": "phase", "stage": stage, "round": round})
		}
	}
	timing := func(stage string, round int, start time.Time, threshold int64) {
		if debug {
			elapsed := time.Since(start).Milliseconds()
			data := gin.H{"kind": "timing", "stage": stage, "round": round, "elapsedMs": elapsed}
			if threshold > 0 {
				data["thresholdMs"] = threshold
				if elapsed > threshold {
					data["overrunMs"] = elapsed - threshold
				}
			}
			emit("pybot_debug", data)
		}
	}
	phase("queue", 0)
	release, err := w.acquire(ctx)
	timing("queue", 0, start, 0)
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if w.cmd == nil {
		start = time.Now()
		phase("startup", 0)
		err := w.startProcess(ctx)
		timing("startup", 0, start, 120000)
		if err != nil {
			return "", err
		}
	}

	prompts := []string{input.Prompt}
	var clauses []string
	if limit > 1 {
		seen := map[string]bool{strings.TrimSpace(input.Prompt): true}
		// Keep punctuation in each question where it is meaningful to PyBot.
		at := 0
		for _, boundary := range experimentClauses.FindAllStringIndex(input.Prompt, -1) {
			end := boundary[0]
			first, _ := utf8.DecodeRuneInString(input.Prompt[end:])
			if strings.ContainsRune("!?！？。", first) {
				end = boundary[1]
			}
			part := strings.TrimSpace(input.Prompt[at:end])
			if part != "" && strings.Trim(part, "!?！？。") != "" {
				clauses = append(clauses, part)
			}
			at = boundary[1]
		}
		if part := strings.TrimSpace(input.Prompt[at:]); part != "" {
			clauses = append(clauses, part)
		}
		if len(clauses) > 1 {
			for _, part := range clauses {
				if !seen[part] && len(prompts) < limit {
					prompts = append(prompts, part)
					seen[part] = true
				}
			}
		}
		if limit == 8 {
			for _, prompt := range append([]string(nil), prompts...) {
				rephrase := trimPolitePrefix(prompt)
				if rephrase != "" && !seen[rephrase] && len(prompts) < limit {
					prompts = append(prompts, rephrase)
					seen[rephrase] = true
				}
			}
		}
	}

	answers := make(map[string]turnResult, len(prompts))
	input.Experiment = true
	for i, prompt := range prompts {
		start := time.Now()
		phase("python", i+1)
		input.Prompt = prompt
		answer, err := w.runTurn(ctx, input)
		timing("python", i+1, start, 60000)
		if err != nil {
			return "", err
		}
		answers[prompt] = answer
		round := experimentRound{Number: i + 1, Reply: answer.Reply, Selected: -1, Candidates: []string{}}
		for index, candidate := range answer.Candidates {
			round.Candidates = append(round.Candidates, candidate.Reply)
			if round.Selected == -1 && answer.Module == candidate.Module && answer.Reply == candidate.Reply {
				round.Selected = index
			}
			if debug {
				round.Debug = append(round.Debug, gin.H{"module": candidate.Module, "priority": candidate.Priority})
			}
		}
		emit("round", round)
	}
	start = time.Now()
	phase("merge", 0)
	final := answers[prompts[0]].Reply
	rule := "native"
	if len(clauses) > 1 {
		var parts []string
		for _, clause := range clauses {
			result := answers[clause]
			if result.Module == "" && limit == 8 {
				result = answers[trimPolitePrefix(clause)]
			}
			if result.Module == "" {
				break
			}
			parts = append(parts, result.Reply)
		}
		if len(parts) == len(clauses) {
			final, rule = strings.Join(parts, "\n"), "all-clauses"
		}
	}
	if debug {
		emit("pybot_debug", gin.H{"kind": "selection", "rule": rule})
	}
	timing("merge", 0, start, 0)
	return final, nil
}

func trimPolitePrefix(prompt string) string {
	for _, prefix := range []string{"please ", "could you please ", "请问", "麻烦你"} {
		if strings.HasPrefix(strings.ToLower(prompt), prefix) {
			return strings.TrimSpace(prompt[len(prefix):])
		}
	}
	return prompt
}

// Each SSE fragment carries its own position so clients can restore the exact
// UTF-8 text without shrinking a logical answer to their per-frame limits.
func experimentFragments(text string, send func(int, string)) {
	const size = 2048
	runes := []rune(text)
	for i := 0; len(runes) > 0; i++ {
		n := min(len(runes), size)
		send(i, string(runes[:n]))
		runes = runes[n:]
	}
}

func chatExperiment(c *gin.Context, req chatRequest, input turn, promptTokens int, generate generateExperiment) {
	ctx := c.Request.Context()
	input.FAQ = req.Experiment.FAQ
	result := gin.H{"id": "chatcmpl-" + uuid.NewString(), "created": time.Now().Unix(), "model": req.Model}
	usage := func(text string) gin.H {
		count, _ := codec.Count(text)
		return gin.H{"prompt_tokens": promptTokens, "completion_tokens": count, "total_tokens": promptTokens + count}
	}
	if !req.Stream {
		var rounds []experimentRound
		var diagnostics []any
		answer, err := generate(ctx, input, experimentRounds(req.Model), req.Experiment.Debug, func(kind string, value any) {
			if kind == "round" {
				rounds = append(rounds, value.(experimentRound))
			} else {
				diagnostics = append(diagnostics, value)
			}
		})
		message := gin.H{"role": "assistant", "content": answer, "pybot_rounds": rounds}
		if len(diagnostics) != 0 {
			message["pybot_debug"] = diagnostics
		}
		reason := "stop"
		if err != nil {
			log.Print(err)
			message["pybot_status"] = experimentError(err)
			reason = "error"
		}
		result["object"], result["usage"] = "chat.completion", usage(answer)
		result["choices"] = []gin.H{{"index": 0, "message": message, "finish_reason": reason}}
		c.JSON(200, result)
		return
	}

	result["object"] = "chat.completion.chunk"
	includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
	if includeUsage {
		result["usage"] = nil
	}
	send := func(value any) { c.SSEvent("", value); c.Writer.Flush() }
	delta := func(value gin.H, reason any) {
		result["choices"] = []gin.H{{"index": 0, "delta": value, "finish_reason": reason, "logprobs": nil}}
		send(result)
	}
	delta(gin.H{"role": "assistant", "content": ""}, nil)
	type update struct {
		kind   string
		value  any
		answer string
		err    error
	}
	updates := make(chan update)
	post := func(u update) {
		select {
		case updates <- u:
		case <-ctx.Done():
		}
	}
	go func() {
		answer, err := generate(ctx, input, experimentRounds(req.Model), req.Experiment.Debug, func(kind string, value any) {
			post(update{kind: kind, value: value})
		})
		post(update{answer: answer, err: err})
	}()
	heartbeat := time.NewTicker(5 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			_, _ = c.Writer.WriteString(": keep-alive\n\n")
			c.Writer.Flush()
		case u := <-updates:
			switch u.kind {
			case "round":
				round := u.value.(experimentRound)
				field := func(area string, index int, text string) {
					experimentFragments(text, func(i int, part string) {
						delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": area, "candidate": index, "fragment": i, "text": part}}, nil)
					})
				}
				delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": "meta", "selected": round.Selected}}, nil)
				for i, reply := range round.Candidates {
					field("candidate", i, reply)
				}
				field("reply", 0, round.Reply)
				delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": "end"}}, nil)
				if req.Experiment.Debug {
					for index, details := range round.Debug {
						delta(gin.H{"pybot_debug": gin.H{"kind": "candidate", "round": round.Number, "candidate": index, "details": details}}, nil)
					}
				}
			case "":
				reason := "stop"
				if u.err != nil {
					log.Print(u.err)
					delta(gin.H{"pybot_status": gin.H{"code": experimentError(u.err)}}, nil)
					reason = "error"
				}
				start := time.Now()
				experimentFragments(u.answer, func(i int, part string) {
					delta(gin.H{"content": part, "pybot_content_fragment": i}, nil)
				})
				if req.Experiment.Debug {
					delta(gin.H{"pybot_debug": gin.H{"kind": "timing", "stage": "transport", "elapsedMs": time.Since(start).Milliseconds()}}, nil)
				}
				delta(gin.H{}, reason)
				if includeUsage {
					result["choices"], result["usage"] = []gin.H{}, usage(u.answer)
					send(result)
				}
				send("[DONE]")
				return
			default:
				delta(gin.H{u.kind: u.value}, nil)
			}
		}
	}
}

func experimentError(err error) string {
	if errors.Is(err, errBusy) {
		return "overloaded"
	}
	return "generation_failed"
}
