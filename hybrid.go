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

const (
	hybridChat = "chat"
	hybridFAQ  = "faq"
)

// One round of a hybrid request, as PyBot actually ran it.
type hybridRound struct {
	Number     int      `json:"round"`
	Prompt     string   `json:"prompt"`
	Reply      string   `json:"reply"`
	Module     string   `json:"module"`
	Candidates []string `json:"candidates"`
	Selected   int      `json:"selected"`
}

type hybridResult struct {
	Answer   string
	Escalate bool
}

type generateHybrid func(context.Context, turn, int, string, func(string, any)) (hybridResult, error)

var hybridClauses = regexp.MustCompile(`[。！？；;!?\n]+[ \t]*|(?i)\s+(?:and then|and also|then)\s+`)

// hybridPrompts keeps the original request first and never repeats an input.
// FAQ rounds only add rephrases that preserve the whole request; chat rounds
// may answer clauses separately.
func hybridPrompts(prompt string, limit int, mode string) (prompts, clauses []string) {
	prompts = []string{prompt}
	seen := map[string]bool{strings.TrimSpace(prompt): true}
	at := 0
	for _, boundary := range hybridClauses.FindAllStringIndex(prompt, -1) {
		end := boundary[0]
		first, _ := utf8.DecodeRuneInString(prompt[end:])
		if strings.ContainsRune("!?！？。", first) {
			end = boundary[1]
		}
		part := strings.TrimSpace(prompt[at:end])
		if part != "" && strings.Trim(part, "!?！？。") != "" {
			clauses = append(clauses, part)
		}
		at = boundary[1]
	}
	if part := strings.TrimSpace(prompt[at:]); part != "" {
		clauses = append(clauses, part)
	}
	if limit <= 1 {
		return prompts, clauses
	}
	if mode == hybridChat && len(clauses) > 1 {
		for _, part := range clauses {
			if !seen[part] && len(prompts) < limit {
				prompts = append(prompts, part)
				seen[part] = true
			}
		}
	}
	if limit == 8 || mode == hybridFAQ {
		for _, candidate := range append([]string(nil), prompts...) {
			rephrase := trimPolitePrefix(candidate)
			if rephrase != "" && !seen[rephrase] && len(prompts) < limit {
				prompts = append(prompts, rephrase)
				seen[rephrase] = true
			}
		}
	}
	return prompts, clauses
}

func (w *worker) hybrid(ctx context.Context, input turn, limit int, mode string, emit func(string, any)) (hybridResult, error) {
	release, err := w.acquire(ctx)
	if err != nil {
		return hybridResult{}, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return hybridResult{}, err
	}
	if w.cmd == nil {
		if err := w.startProcess(ctx); err != nil {
			return hybridResult{}, err
		}
	}

	prompts, clauses := hybridPrompts(input.Prompt, limit, mode)
	input.FAQ = mode == hybridFAQ
	// Keep every candidate so the caller can show what each round produced.
	input.Experiment = true
	answers := make(map[string]turnResult, len(prompts))
	faqAnswers := map[string]bool{}
	for i, prompt := range prompts {
		current := input
		current.Prompt = prompt
		turnCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		answer, err := w.runTurn(turnCtx, current)
		cancel()
		if err != nil {
			return hybridResult{}, err
		}
		answers[prompt] = answer
		emit("round", hybridRound{
			Number: i + 1, Prompt: prompt, Reply: answer.Reply, Module: answer.Module,
			Candidates: candidateReplies(answer), Selected: selectedCandidate(answer),
		})
		if mode == hybridFAQ {
			if adopted, ok := adoptFAQ(answer, answer.FAQVerified); ok {
				faqAnswers[adopted] = true
			}
		}
	}
	if mode == hybridFAQ {
		// Only one adopted FAQ answer may cover the whole request.
		if len(faqAnswers) != 1 {
			return hybridResult{Escalate: true}, nil
		}
		for answer := range faqAnswers {
			return hybridResult{Answer: answer}, nil
		}
	}

	final := answers[prompts[0]].Reply
	if len(clauses) > 1 {
		var parts []string
		for _, clause := range clauses {
			result, ok := answers[clause]
			if !ok && limit == 8 {
				result, ok = answers[trimPolitePrefix(clause)]
			}
			if !ok || result.Module == "" {
				break
			}
			parts = append(parts, result.Reply)
		}
		if len(parts) == len(clauses) {
			final = strings.Join(parts, "\n")
		}
	}
	return hybridResult{Answer: final}, nil
}

// adoptFAQ 按原问核对译问采用的 FAQ 答案。只有来源条目、行号和实际采纳范围都能
// 精确对应时才复用人工原答；指向不同条目或不同链接、仅译问命中而原问无法核实
// 覆盖范围时都不采用；原问完整命中而译问无结果时保留原问的人工原答。
func adoptFAQ(answer turnResult, verify bool) (string, bool) {
	translated := ""
	if answer.Module == faqModule {
		translated = strings.TrimSpace(answer.Reply)
	}
	if !verify {
		return translated, translated != ""
	}
	original := strings.TrimSpace(answer.SourceFAQ)
	switch {
	case original != "" && translated != "":
		if sameFAQTrace(answer.SourceFAQTrace, answer.FAQTrace) {
			return original, true
		}
		return "", false
	case original != "":
		return original, true
	default:
		return "", false
	}
}

// sameFAQTrace 要求两次命中按顺序采纳同一批来源条目和同一批行号。
func sameFAQTrace(original, translated []faqTrace) bool {
	if len(original) == 0 || len(original) != len(translated) {
		return false
	}
	for index := range original {
		if original[index].Entry != translated[index].Entry {
			return false
		}
		left, right := original[index].Line, translated[index].Line
		if (left == nil) != (right == nil) || left != nil && *left != *right {
			return false
		}
	}
	return true
}

func candidateReplies(answer turnResult) []string {
	replies := make([]string, 0, len(answer.Candidates))
	for _, candidate := range answer.Candidates {
		replies = append(replies, candidate.Reply)
	}
	return replies
}

func selectedCandidate(answer turnResult) int {
	for index, candidate := range answer.Candidates {
		if candidate.Module == answer.Module && candidate.Reply == answer.Reply {
			return index
		}
	}
	return -1
}

func hybridError(err error) string {
	switch {
	case errors.Is(err, errBusy):
		return "overloaded"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "generation_failed"
	}
}

func hybridEscalation() gin.H {
	return gin.H{"id": "call_" + uuid.NewString(), "type": "function", "function": gin.H{"name": escalationTool, "arguments": "{}"}}
}

func chatHybrid(c *gin.Context, req chatRequest, input turn, promptTokens int, generate generateHybrid) {
	ctx := c.Request.Context()
	mode := req.PyBotMode
	input.FAQ = mode == hybridFAQ
	if req.Translation != nil {
		input.SourcePrompt = req.Translation.SourceQuestion
		input.FAQEnglish = req.Translation.FAQ
	}
	limit := experimentRounds(req.Model)
	result := gin.H{"id": "chatcmpl-" + uuid.NewString(), "created": time.Now().Unix(), "model": req.Model}
	usage := func(text string) gin.H {
		count, _ := codec.Count(text)
		return gin.H{"prompt_tokens": promptTokens, "completion_tokens": count, "total_tokens": promptTokens + count}
	}

	if !req.Stream {
		var rounds []hybridRound
		answer, err := generate(ctx, input, limit, mode, func(kind string, value any) {
			if kind == "round" {
				rounds = append(rounds, value.(hybridRound))
			}
		})
		message := gin.H{"role": "assistant"}
		reason, text := "stop", ""
		switch {
		case err != nil:
			log.Print(err)
			message["content"] = nil
			message["pybot_status"] = gin.H{"code": hybridError(err)}
			reason = "error"
		case answer.Escalate:
			message["content"] = nil
			message["tool_calls"] = []gin.H{hybridEscalation()}
			reason = "tool_calls"
		default:
			var count int
			text, reason, count, err = req.truncate(answer.Answer)
			if err != nil {
				fail(c, 500, "tokenization_failed", nil, "Tokenization failed.")
				return
			}
			message["content"] = text
			_ = count
		}
		if len(rounds) > 0 {
			message["pybot_rounds"] = rounds
		}
		result["object"], result["usage"] = "chat.completion", usage(text)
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
		result hybridResult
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
		answer, err := generate(ctx, input, limit, mode, func(kind string, value any) {
			post(update{kind: kind, value: value})
		})
		post(update{result: answer, err: err})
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
				round := u.value.(hybridRound)
				field := func(area string, index int, text string) {
					experimentFragments(text, func(i int, part string) {
						delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": area, "candidate": index, "fragment": i, "text": part}}, nil)
					})
				}
				delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": "meta", "selected": round.Selected, "module": round.Module}}, nil)
				for i, reply := range round.Candidates {
					field("candidate", i, reply)
				}
				field("reply", 0, round.Reply)
				delta(gin.H{"pybot_round": gin.H{"round": round.Number, "area": "end"}}, nil)
			case "":
				reason, text := "stop", ""
				switch {
				case u.err != nil:
					log.Print(u.err)
					delta(gin.H{"pybot_status": gin.H{"code": hybridError(u.err)}}, nil)
					reason = "error"
				case u.result.Escalate:
					call := hybridEscalation()
					call["index"] = 0
					delta(gin.H{"tool_calls": []gin.H{call}}, nil)
					reason = "tool_calls"
				default:
					var err error
					text, reason, _, err = req.truncate(u.result.Answer)
					if err != nil {
						delta(gin.H{"pybot_status": gin.H{"code": "generation_failed"}}, nil)
						reason = "error"
						text = ""
					}
					experimentFragments(text, func(i int, part string) {
						delta(gin.H{"content": part, "pybot_content_fragment": i}, nil)
					})
				}
				delta(gin.H{}, reason)
				if includeUsage {
					result["choices"], result["usage"] = []gin.H{}, usage(text)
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
