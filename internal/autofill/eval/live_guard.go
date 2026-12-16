package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bharathvbcr/Vani/internal/autofill"
)

// ErrPersonalValueInPrompt is returned by an asker wrapped with GuardPersonalValues when a
// persona personal value appears in the prompt it was about to send.
var ErrPersonalValueInPrompt = errors.New("eval: refusing live rework: a persona personal value is in the prompt")

// LoadPersonaBank reads an eval-persona-bank.json file.
func LoadPersonaBank(path string) (PersonaBankFile, error) {
	p, err := readJSON[PersonaBankFile](path)
	if err != nil {
		return PersonaBankFile{}, fmt.Errorf("eval: read persona bank: %w", err)
	}
	return p, nil
}

// jsonStringForms is s as it appears inside a JSON string literal, encoded with and without
// HTML escaping (quotes stripped).
func jsonStringForms(s string) []string {
	var out []string
	for _, escapeHTML := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(escapeHTML)
		if err := enc.Encode(s); err != nil {
			continue
		}
		lit := strings.TrimSuffix(b.String(), "\n")
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(lit, "\""), "\""))
	}
	return out
}

// GuardPersonalValues wraps every asker pa builds so that a prompt carrying any of the
// persona's personal values (case-insensitive) is refused before the model is called. Review
// withholds personal values itself; this is the eval's own fail-closed check in front of a live
// model, so a withholding regression costs a failed run, never a sent value.
func GuardPersonalValues(pa PortalAsker, persona PersonaBankFile) PortalAsker {
	var values []string
	for _, v := range persona.PersonalValues {
		t := strings.ToLower(strings.TrimSpace(v))
		if t == "" {
			continue
		}
		// The user prompt JSON-encodes its strings, so a value is also looked for in its
		// encoded forms (with and without HTML escaping: & is \u0026 or &).
		values = append(values, t)
		for _, enc := range jsonStringForms(t) {
			if enc != t {
				values = append(values, enc)
			}
		}
	}
	return func(portal string) (autofill.Asker, error) {
		ask, err := pa(portal)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, system, user string, schema json.RawMessage) (string, error) {
			prompt := strings.ToLower(system + "\n" + user)
			for _, v := range values {
				if strings.Contains(prompt, v) {
					return "", ErrPersonalValueInPrompt
				}
			}
			return ask(ctx, system, user, schema)
		}, nil
	}
}
