package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode"
)

const escalationTool = "escalate_model"

type faqAnswers map[string]string

func faqKey(question string) string {
	question = strings.TrimRightFunc(strings.TrimSpace(question), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("?!。？！.", r)
	})
	return strings.ToLower(strings.Join(strings.Fields(question), " "))
}

func loadFAQ(path string) (faqAnswers, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read FAQ: %w", err)
	}
	var entries []struct {
		Questions []string `json:"questions"`
		Answer    string   `json:"answer"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("parse FAQ: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("FAQ must contain at least one entry")
	}
	answers := make(faqAnswers)
	for i, entry := range entries {
		answer := strings.TrimSpace(entry.Answer)
		if answer == "" || len(entry.Questions) == 0 {
			return nil, fmt.Errorf("FAQ entry %d needs questions and an answer", i+1)
		}
		for _, question := range entry.Questions {
			key := faqKey(question)
			if key == "" || (answers[key] != "" && answers[key] != answer) {
				return nil, fmt.Errorf("empty or conflicting question in FAQ entry %d", i+1)
			}
			answers[key] = answer
		}
	}
	return answers, nil
}
