package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRealExperimentSeparatesFAQAndKeepsRounds(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	require.NoError(t, w.start(t.Context()))
	handler := routerWithExperiment(w.reply, w.experiment, faqAnswers{faqKey("Hello"): "FAQ\n😀"})
	for _, model := range []string{"pybot", "pybot-thinking", "pybot-deep-thinking"} {
		t.Run(model, func(t *testing.T) {
			prompt := "Hello"
			if model != "pybot" {
				prompt = "What is 2 + 2? What is 3 + 9? What is 2 + 6? What is 3 + 4?"
			}
			var withoutDebug any
			for _, debug := range []bool{false, true} {
				body, err := json.Marshal(map[string]any{
					"model": model, "messages": []map[string]string{{"role": "user", "content": prompt}},
					"seed": 7, "max_tokens": 1, "stop": " ", "pybot_experiment": experimentOptions{FAQ: true, Debug: debug},
					"tools":       []map[string]any{{"type": "function", "function": map[string]string{"name": escalationTool}}},
					"tool_choice": "auto",
				})
				require.NoError(t, err)
				response := post(handler, string(body))
				require.Equal(t, 200, response.Code, response.Body.String())
				var output struct {
					Model   string
					Choices []struct {
						Message map[string]any
						Finish  string `json:"finish_reason"`
					}
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &output))
				require.Equal(t, model, output.Model)
				choice := output.Choices[0]
				require.Equal(t, "stop", choice.Finish)
				require.Greater(t, len(choice.Message["content"].(string)), 1)
				require.NotContains(t, choice.Message, "tool_calls")
				rounds := choice.Message["pybot_rounds"].([]any)
				want := map[string]int{"pybot": 1, "pybot-thinking": 3, "pybot-deep-thinking": 5}
				require.Len(t, rounds, want[model])
				if model == "pybot" {
					require.Equal(t, "FAQ\n😀", choice.Message["pybot_faq"])
				} else {
					require.NotContains(t, choice.Message, "pybot_faq")
				}
				if debug {
					require.Contains(t, choice.Message, "pybot_debug")
					for _, round := range rounds {
						delete(round.(map[string]any), "debug")
					}
					delete(choice.Message, "pybot_debug")
					require.Equal(t, withoutDebug, choice.Message)
				} else {
					withoutDebug = choice.Message
				}
			}
		})
	}
	response := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"2+2等于几？7+5等于几？"}],"seed":0,"pybot_experiment":{"debug":true}}`)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"priority":-999.5`)
	require.NotContains(t, response.Body.String(), `"pybot_status"`)
}

func TestExperimentStreamKeepsLongUnicode(t *testing.T) {
	long := strings.Repeat("🌱中文\n", 180_000) + "尾"
	handler := routerWithExperiment(nil, func(_ context.Context, input turn, limit int, debug bool, emit func(string, any)) (string, error) {
		require.Equal(t, "Hello", input.Prompt)
		require.Equal(t, 1, limit)
		emit("round", experimentRound{Number: 1, Reply: long, Candidates: []string{long}, Selected: 0})
		return long, nil
	}, faqAnswers{faqKey("Hello"): long})
	response := post(handler, `{"model":"pybot","messages":[{"role":"user","content":"Hello"}],"stream":true,"pybot_experiment":{"faq":true}}`)
	require.Equal(t, 200, response.Code, response.Body.String())
	var faq, reply, candidate, content strings.Builder
	var finish, done int
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			done++
			continue
		}
		var chunk struct {
			Model   string
			Choices []struct {
				Finish string `json:"finish_reason"`
				Delta  struct {
					Content string
					FAQ     struct{ Text string }       `json:"pybot_faq"`
					Round   struct{ Text, Area string } `json:"pybot_round"`
				}
			}
		}
		require.NoError(t, json.Unmarshal([]byte(data), &chunk))
		require.Equal(t, "pybot", chunk.Model)
		choice := chunk.Choices[0]
		if choice.Finish != "" {
			finish++
		}
		faq.WriteString(choice.Delta.FAQ.Text)
		content.WriteString(choice.Delta.Content)
		switch choice.Delta.Round.Area {
		case "reply":
			reply.WriteString(choice.Delta.Round.Text)
		case "candidate":
			candidate.WriteString(choice.Delta.Round.Text)
		}
	}
	require.Equal(t, 1, finish)
	require.Equal(t, 1, done)
	for _, text := range []string{faq.String(), reply.String(), candidate.String(), content.String()} {
		if text != long {
			t.Fatalf("reassembled text length = %d, want %d", len(text), len(long))
		}
	}
}
