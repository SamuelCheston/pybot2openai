package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/tiktoken-go/tokenizer"
)

//go:embed openapi.json
var openAPI []byte

var schema = func() *jsonschema.Resolved {
	var spec struct {
		Components struct{ Schemas map[string]*jsonschema.Schema }
	}
	if err := json.Unmarshal(openAPI, &spec); err != nil {
		panic(err)
	}
	resolved, err := spec.Components.Schemas["ChatRequest"].Resolve(nil)
	if err != nil {
		panic(err)
	}
	return resolved
}()

var codec = func() tokenizer.Codec {
	c, err := tokenizer.Get(tokenizer.Cl100kBase)
	if err != nil {
		panic(err)
	}
	return c
}()

type experimentOptions struct {
	FAQ   bool `json:"faq"`
	Debug bool `json:"debug"`
}

type translationOptions struct {
	Target         string         `json:"target"`
	SourceQuestion string         `json:"source_question"`
	FAQ            []faqCopyEntry `json:"faq"`
}

type chatRequest struct {
	Experiment  *experimentOptions  `json:"pybot_experiment"`
	PyBotMode   string              `json:"pybot_mode"`
	Translation *translationOptions `json:"pybot_translation"`
	Model       string
	Messages    []struct {
		Role    string
		Content any
	}
	Stream        bool
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	MaxTokens           int `json:"max_tokens"`
	MaxCompletionTokens int `json:"max_completion_tokens"`
	Seed                *int64
	Stop                any
	Tools               []json.RawMessage
	ToolChoice          string `json:"tool_choice"`
}

func parse(data []byte) (chatRequest, error) {
	var raw any
	var r chatRequest
	if err := json.Unmarshal(data, &raw); err != nil {
		return r, errors.New("invalid JSON body")
	}
	if err := schema.Validate(raw); err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	if r.StreamOptions != nil && !r.Stream {
		return r, errors.New("stream_options requires stream=true")
	}
	if r.MaxTokens > 0 && r.MaxCompletionTokens > 0 {
		return r, errors.New("specify only one token limit")
	}
	if r.Experiment == nil && r.ToolChoice == "auto" && len(r.Tools) == 0 {
		return r, errors.New("auto tool choice requires the escalation tool")
	}
	if r.Experiment != nil && r.PyBotMode != "" {
		return r, errors.New("pybot_mode and pybot_experiment are mutually exclusive")
	}
	if r.PyBotMode != "" && r.PyBotMode != hybridChat && r.PyBotMode != hybridFAQ {
		return r, errors.New("pybot_mode must be chat or faq")
	}
	if r.Translation != nil && r.PyBotMode != hybridFAQ {
		return r, errors.New("pybot_translation requires pybot_mode faq")
	}
	return r, nil
}

func (r chatRequest) conversation() (turn, int, error) {
	t := turn{History: make([][2]string, 0), Seed: r.Seed}
	var texts []string
	last := ""
	total, tokens := 0, 0
	for i, m := range r.Messages {
		text, ok := m.Content.(string)
		if !ok {
			var b strings.Builder
			for _, part := range m.Content.([]any) {
				b.WriteString(part.(map[string]any)["text"].(string))
			}
			text = b.String()
		}
		size := utf8.RuneCountInString(text)
		total += size
		if strings.TrimSpace(text) == "" || size > 8192 || total > 65536 {
			return t, 0, fmt.Errorf("empty or oversized message or conversation at messages[%d]", i)
		}
		n, err := codec.Count(text)
		if err != nil {
			return t, 0, err
		}
		tokens += n
		if m.Role == "system" || m.Role == "developer" {
			continue
		}
		if last == m.Role {
			texts[len(texts)-1] += "\n" + text
		} else {
			if last == "" && m.Role != "user" {
				return t, 0, errors.New("conversation must start with a user message")
			}
			texts = append(texts, text)
		}
		last = m.Role
	}
	if last != "user" {
		return t, 0, errors.New("conversation must end with a user message")
	}
	for len(texts) > 1 {
		t.History = append(t.History, [2]string{texts[0], texts[1]})
		texts = texts[2:]
	}
	t.Prompt = texts[0]
	return t, tokens, nil
}

func (r chatRequest) truncate(text string) (string, string, int, error) {
	switch stop := r.Stop.(type) {
	case string:
		text, _, _ = strings.Cut(text, stop)
	case []any:
		for _, s := range stop {
			text, _, _ = strings.Cut(text, s.(string))
		}
	}
	ids, _, err := codec.Encode(text)
	if err != nil {
		return "", "", 0, err
	}
	limit := max(r.MaxTokens, r.MaxCompletionTokens)
	if limit == 0 || len(ids) <= limit {
		return text, "stop", len(ids), nil
	}
	s, err := codec.Decode(ids[:limit])
	if err != nil {
		return "", "", 0, err
	}
	s = strings.ToValidUTF8(s, "")
	n, err := codec.Count(s)
	return s, "length", n, err
}
