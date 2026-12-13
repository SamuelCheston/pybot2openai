package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const escalationTool = "escalate_model"

const faqModule = "portal_faq"

type faqEntry struct {
	Questions []string `json:"questions"`
	Answer    string   `json:"answer"`
}

func loadFAQ(path string) ([]faqEntry, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read FAQ: %w", err)
	}
	var entries []faqEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("parse FAQ: %w", err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("FAQ must contain at least one entry")
	}
	answers := make(map[string]string)
	for i := range entries {
		entry := &entries[i]
		entry.Answer = strings.TrimSpace(entry.Answer)
		if entry.Answer == "" || len(entry.Questions) == 0 {
			return nil, fmt.Errorf("FAQ entry %d needs questions and an answer", i+1)
		}
		for _, question := range entry.Questions {
			key := strings.ToLower(strings.Join(strings.Fields(strings.TrimRight(strings.TrimSpace(question), "?!。？！.")), " "))
			if key == "" || (answers[key] != "" && answers[key] != entry.Answer) {
				return nil, fmt.Errorf("empty or conflicting question in FAQ entry %d", i+1)
			}
			answers[key] = entry.Answer
		}
	}
	return entries, nil
}
