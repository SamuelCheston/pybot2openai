package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/require"
)

func post(handler http.Handler, data string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://localhost/v1/chat/completions", strings.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	return w
}

func TestInvalid(t *testing.T) {
	h := router(func(context.Context, turn) (turnResult, error) {
		t.Fatal("invalid request reached worker")
		return turnResult{}, nil
	})
	for _, suffix := range []string{
		`"tools":[{"type":"function"}]`, `"n":2`, `"max_tokens":0`, `"stop":""`, `"unknown":1`,
		`"max_tokens":2,"max_completion_tokens":1`, `"stream_options":{"include_usage":true}`,
		`"response_format":{"type":"json_object"}`, `"temperature":3`, `"messages":[]`,
		`"pybot_translation":{"target":"zh"}`, `"pybot_translation":{"target":"fr"}`, `"pybot_translation":{}`,
		`"pybot_translation":{"target":"zh","source_question":""}`, `"pybot_translation":{"target":"zh","extra":1}`,
		`"pybot_mode":"faq","pybot_translation":{"target":"zh","faq":[{"index":0}]}`,
		`"pybot_mode":"faq","pybot_translation":{"target":"zh","faq":[{"index":0,"questions":["a"],"answer":"b","extra":1}]}`,
		`"messages":[{"role":"user","content":" "}] `, `"messages":[{"role":"assistant","content":"hi"}]`,
		`"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]`,
	} {
		t.Run(suffix, func(t *testing.T) {
			body := `{"model":"pybot",`
			if !strings.HasPrefix(suffix, `"messages"`) {
				body += `"messages":[{"role":"user","content":"hello"}],`
			}
			w := post(h, body+suffix+"}")
			require.Equal(t, 400, w.Code)
			require.Contains(t, w.Body.String(), "invalid_request_error")
		})
	}
	require.Equal(t, 400, post(h, "{").Code)
	require.Equal(t, 404, post(h, `{"model":"missing","messages":[{"role":"user","content":"hi"}]}`).Code)
}

func TestModelsHostAllowlist(t *testing.T) {
	handler := router(nil, "www.lan", "192.168.2.183")
	for host, status := range map[string]int{
		"localhost:2801":     200,
		"127.0.0.1:2801":     200,
		"WWW.LAN:2801":       200,
		"192.168.2.183:2801": 200,
		"other.lan:2801":     400,
	} {
		request := httptest.NewRequest("GET", "http://"+host+"/v1/models", nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		require.Equal(t, status, response.Code, host)
	}
}

func TestStream(t *testing.T) {
	h := router(func(_ context.Context, input turn) (turnResult, error) {
		require.Equal(t, "Hello\nworld", input.Prompt)
		return turnResult{Reply: "Hello, world"}, nil
	})
	w := post(h, `{"model":"pybot","messages":[{"role":"system","content":"ignored"},{"role":"user","content":[{"type":"text","text":"Hello"}]},{"role":"user","content":"world"}],"stream":true,"max_completion_tokens":1}`)
	require.Equal(t, 200, w.Code)
	require.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream"))
	require.True(t, w.Flushed)
	require.Contains(t, w.Body.String(), `"finish_reason":"length"`)
	require.NotContains(t, w.Body.String(), `"usage"`)
	require.True(t, strings.HasSuffix(w.Body.String(), "data:[DONE]\n\n"))
}

func TestLimits(t *testing.T) {
	for _, tc := range []struct {
		input, output, reason string
		limit, count          int
		stop                  any
	}{
		{"Hello, world", "Hello", "stop", 0, 1, []any{"world", ","}},
		{"Hello, world", "Hello", "length", 1, 1, nil},
		{"😀", "", "length", 1, 0, nil},
	} {
		r := chatRequest{Stop: tc.stop, MaxTokens: tc.limit}
		text, reason, count, err := r.truncate(tc.input)
		require.NoError(t, err)
		require.Equal(t, tc.output, text)
		require.Equal(t, tc.reason, reason)
		require.Equal(t, tc.count, count)
	}
}

func TestErrorsBeforeSSE(t *testing.T) {
	for err, status := range map[error]int{errBusy: 503, context.DeadlineExceeded: 504} {
		h := router(func(context.Context, turn) (turnResult, error) { return turnResult{}, err })
		w := post(h, `{"model":"pybot","messages":[{"role":"user","content":"hello"}],"stream":true}`)
		require.Equal(t, status, w.Code)
		require.True(t, json.Valid(w.Body.Bytes()))
	}
}

func TestFAQEscalation(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	file := filepath.Join(t.TempDir(), "faq.json")
	require.NoError(t, os.WriteFile(file, []byte(`[{"questions":["官网在哪","Where is the website"],"answer":"门户主页：https://samuelcheston.com\n经典版项目档案：https://classic.samuelcheston.com"}]`), 0o600))
	faq, err := loadFAQ(file)
	require.NoError(t, err)
	w.faq = faq
	h := router(w.reply)
	const tool = `"tools":[{"type":"function","function":{"name":"escalate_model","parameters":{"type":"object","properties":{},"additionalProperties":false}}}]`
	for _, tc := range []struct {
		question, options, want string
	}{
		{" 官网在哪？！ ", tool, `"content":"门户主页：https://samuelcheston.com"`},
		{"WHERE  IS THE WEBSITE?", tool + `,"stream":true`, `"finish_reason":"stop"`},
		{"我想打开主页，能给我链接吗？", tool, `"content":"门户主页：https://samuelcheston.com"`},
		{"Could you give me a link to the homepage?", tool, `"content":"门户主页：https://samuelcheston.com"`},
		{"Where is the website for my bakery?", tool, `"finish_reason":"tool_calls"`},
		{"官网和管理端分别在哪？", tool, `"finish_reason":"tool_calls"`},
		{"官网和管理端分别在哪？", tool + `,"stream":true`, `"finish_reason":"tool_calls"`},
		{"你好", tool + `,"tool_choice":"none"`, `"finish_reason":"stop"`},
	} {
		t.Run(tc.question+tc.options, func(t *testing.T) {
			question, err := json.Marshal(tc.question)
			require.NoError(t, err)
			w := post(h, `{"model":"pybot","messages":[{"role":"user","content":`+string(question)+`}],`+tc.options+`}`)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), tc.want)
			if strings.Contains(tc.want, `"tool_calls"`) {
				require.Contains(t, w.Body.String(), `"arguments":"{}","name":"escalate_model"`)
			} else {
				require.NotContains(t, w.Body.String(), `"tool_calls"`)
			}
		})
	}
}

func TestWorkerSDK(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python and PyBot")
	}
	w := newWorker(".venv/bin/python")
	defer w.close()
	ctx := t.Context()
	require.NoError(t, w.start(ctx))
	server := httptest.NewServer(router(w.reply))
	defer server.Close()
	client := openai.NewClient(option.WithAPIKey("local"), option.WithBaseURL(server.URL+"/v1/"), option.WithMaxRetries(0))
	models, err := client.Models.List(ctx)
	require.NoError(t, err)
	require.Len(t, models.Data, 3)
	require.Equal(t, "pybot", models.Data[0].ID)
	model, err := client.Models.Get(ctx, "pybot")
	require.NoError(t, err)
	require.Equal(t, "huggingface", model.OwnedBy)
	params := openai.ChatCompletionNewParams{Model: "pybot", Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("Hi, I'm Sam")}}
	first, err := client.Chat.Completions.New(ctx, params)
	require.NoError(t, err)
	require.Contains(t, first.Choices[0].Message.Content, "Sam")
	require.Equal(t, first.Usage.PromptTokens+first.Usage.CompletionTokens, first.Usage.TotalTokens)
	params.Messages = append(params.Messages, first.Choices[0].Message.ToParam(), openai.UserMessage("What's my name?"))
	params.StreamOptions.IncludeUsage = openai.Bool(true)
	stream := client.Chat.Completions.NewStreaming(ctx, params)
	defer stream.Close()
	var text, id, finish string
	var usage bool
	for stream.Next() {
		chunk := stream.Current()
		if id == "" {
			id = chunk.ID
		}
		require.Equal(t, id, chunk.ID)
		if len(chunk.Choices) == 0 {
			usage = chunk.Usage.TotalTokens > 0
			continue
		}
		text += chunk.Choices[0].Delta.Content
		finish = chunk.Choices[0].FinishReason
	}
	require.NoError(t, stream.Err())
	require.Contains(t, text, "Sam")
	require.Equal(t, "stop", finish)
	require.True(t, usage)

	// Interrupt a running exchange, then verify restart and cold history replay.
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	_, err = w.reply(short, turn{History: [][2]string{}, Prompt: "hello"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, w.cmd)
	reply, err := w.reply(ctx, turn{History: [][2]string{{"Hi, I'm Alice", "Welcome!"}}, Prompt: "What's my name?"})
	require.NoError(t, err)
	require.Contains(t, reply.Reply, "Alice")
	fresh, err := w.reply(ctx, turn{History: [][2]string{}, Prompt: "What's my name?"})
	require.NoError(t, err)
	require.NotContains(t, fresh.Reply, "Alice")
}
