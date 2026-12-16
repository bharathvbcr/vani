package eval

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/bharathvbcr/Vani/internal/autofill"
	"github.com/bharathvbcr/Vani/internal/decide/llmbackend"
)

var requiredSystemDirectives = []string{
	`{"fields":[...]}`,
	`action "keep"`,
	`action "set"`,
	`action "flag"`,
	`"value_withheld"`,
	`"typed"`,
	`untrusted`,
}

type promptPagePayload struct {
	Today  string `json:"today"`
	Fields []struct {
		ID string `json:"id"`
	} `json:"fields"`
	SavedAnswers []struct {
		Key string `json:"key"`
	} `json:"saved_answers"`
}

type replayReplyContract struct {
	Fields []struct {
		ID   string   `json:"id"`
		From []string `json:"from"`
	} `json:"fields"`
}

type reworkSchemaContract struct {
	Type       string   `json:"type"`
	Required   []string `json:"required"`
	Properties struct {
		Fields struct {
			Type  string `json:"type"`
			Items struct {
				Type       string   `json:"type"`
				Required   []string `json:"required"`
				Properties struct {
					Action struct {
						Enum []string `json:"enum"`
					} `json:"action"`
				} `json:"properties"`
			} `json:"items"`
		} `json:"fields"`
	} `json:"properties"`
}

// ValidateReworkPromptContract verifies that Stage 3 rework replay receives well-formed
// system instructions, user prompt payload (including expected field IDs and bank keys),
// and JSON response schema. It fails closed on empty, malformed, or drifted inputs.
func ValidateReworkPromptContract(system, user string, schema json.RawMessage, replayReply string, req *autofill.Request) error {
	if strings.TrimSpace(system) == "" {
		return fmt.Errorf("prompt contract: system prompt is empty")
	}
	for _, directive := range requiredSystemDirectives {
		if !strings.Contains(system, directive) {
			return fmt.Errorf("prompt contract: system prompt missing required directive %q", directive)
		}
	}

	if err := validateSchemaContract(schema); err != nil {
		return err
	}

	page, err := parseUserPromptPage(user)
	if err != nil {
		return err
	}

	fieldIDs := make(map[string]bool, len(page.Fields))
	for i, f := range page.Fields {
		if strings.TrimSpace(f.ID) == "" {
			return fmt.Errorf("prompt contract: user prompt field %d has empty id", i)
		}
		fieldIDs[f.ID] = true
	}

	bankKeys := make(map[string]bool, len(page.SavedAnswers))
	for i, a := range page.SavedAnswers {
		if strings.TrimSpace(a.Key) == "" {
			return fmt.Errorf("prompt contract: user prompt saved_answers[%d] has empty key", i)
		}
		bankKeys[a.Key] = true
	}

	if req != nil {
		reqFieldIDs := make(map[string]bool, len(req.Fields))
		hasReviewable := false
		for _, f := range req.Fields {
			reqFieldIDs[f.ID] = true
			if f.Kind != "file" && f.Kind != "password" && f.Kind != "hidden" {
				hasReviewable = true
			}
		}
		if hasReviewable && len(page.Fields) == 0 {
			return fmt.Errorf("prompt contract: user prompt has no fields for request with %d fields", len(req.Fields))
		}
		for id := range fieldIDs {
			if !reqFieldIDs[id] {
				return fmt.Errorf("prompt contract: user prompt carries unknown field id %q", id)
			}
		}
		reqBankKeys := make(map[string]bool, len(req.Bank))
		for _, a := range req.Bank {
			reqBankKeys[a.Key] = true
		}
		if len(req.Bank) > 0 && len(page.SavedAnswers) == 0 {
			return fmt.Errorf("prompt contract: user prompt has no saved_answers for request with %d bank entries", len(req.Bank))
		}
		for key := range bankKeys {
			if !reqBankKeys[key] {
				return fmt.Errorf("prompt contract: user prompt carries unknown bank key %q", key)
			}
		}
		return nil
	}

	if len(page.Fields) == 0 {
		return fmt.Errorf("prompt contract: user prompt contains no fields")
	}
	if strings.TrimSpace(replayReply) != "" {
		var rep replayReplyContract
		if err := json.Unmarshal([]byte(replayReply), &rep); err != nil {
			return fmt.Errorf("prompt contract: parse replay reply: %w", err)
		}
		for _, item := range rep.Fields {
			if item.ID != "" && !fieldIDs[item.ID] {
				return fmt.Errorf("prompt contract: user prompt missing field id %q referenced by replay", item.ID)
			}
			for _, key := range item.From {
				if key != "" && !bankKeys[key] {
					return fmt.Errorf("prompt contract: user prompt missing bank key %q referenced by replay", key)
				}
			}
		}
	}
	return nil
}

func validateSchemaContract(schema json.RawMessage) error {
	if len(strings.TrimSpace(string(schema))) == 0 {
		return fmt.Errorf("prompt contract: schema is empty")
	}
	var sc reworkSchemaContract
	if err := json.Unmarshal(schema, &sc); err != nil {
		return fmt.Errorf("prompt contract: invalid schema json: %w", err)
	}
	if sc.Type != "object" {
		return fmt.Errorf("prompt contract: schema type=%q, want object", sc.Type)
	}
	if !slices.Contains(sc.Required, "fields") {
		return fmt.Errorf("prompt contract: schema missing required key \"fields\"")
	}
	if sc.Properties.Fields.Type != "array" {
		return fmt.Errorf("prompt contract: schema properties.fields.type=%q, want array", sc.Properties.Fields.Type)
	}
	for _, reqKey := range []string{"id", "action", "reason"} {
		if !slices.Contains(sc.Properties.Fields.Items.Required, reqKey) {
			return fmt.Errorf("prompt contract: schema field item missing required key %q", reqKey)
		}
	}
	for _, action := range []string{autofill.ActionKeep, autofill.ActionSet, autofill.ActionFlag} {
		if !slices.Contains(sc.Properties.Fields.Items.Properties.Action.Enum, action) {
			return fmt.Errorf("prompt contract: schema action enum missing %q", action)
		}
	}
	return nil
}

func parseUserPromptPage(user string) (promptPagePayload, error) {
	if strings.TrimSpace(user) == "" {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt is empty")
	}
	beginIdx := strings.Index(user, llmbackend.BeginMarker)
	endIdx := strings.LastIndex(user, llmbackend.EndMarker)
	if beginIdx < 0 || endIdx < 0 || endIdx <= beginIdx+len(llmbackend.BeginMarker) {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt missing untrusted framing markers")
	}
	framed := user[beginIdx+len(llmbackend.BeginMarker) : endIdx]
	start := strings.Index(framed, "<page>")
	end := strings.LastIndex(framed, "</page>")
	if start < 0 || end < 0 || end <= start+len("<page>") {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt missing <page>...</page> payload")
	}
	rawJSON := strings.TrimSpace(framed[start+len("<page>") : end])
	var page promptPagePayload
	if err := json.Unmarshal([]byte(rawJSON), &page); err != nil {
		return promptPagePayload{}, fmt.Errorf("prompt contract: malformed <page> json: %w", err)
	}
	if strings.TrimSpace(page.Today) == "" {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt missing today date")
	}
	if page.Fields == nil {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt missing fields list")
	}
	if page.SavedAnswers == nil {
		return promptPagePayload{}, fmt.Errorf("prompt contract: user prompt missing saved_answers list")
	}
	return page, nil
}
