package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestKBCheckFlagsInvalidStackAndProfileOverflow(t *testing.T) {
	tooLongSkill := strings.Repeat("s", kbMaxSkillNameBytes+5)
	kb := map[string]any{
		"projects": []any{
			map[string]any{
				"title": "Alpha",
				"stack": tooLongSkill,
			},
		},
	}

	bank := &Bank{
		Entries: map[string]*BankEntry{
			"e1": {
				Title: "Systems Engineer",
				Stack: "Go, Rust\x00bad",
			},
		},
		Bullets: map[string]*Bullet{},
	}
	for i := 0; i < kbMaxProfileChunks+3; i++ {
		id := fmt.Sprintf("b%04d", i)
		bank.Entries["e1"].Bullets = append(bank.Entries["e1"].Bullets, id)
		bank.Bullets[id] = &Bullet{Text: fmt.Sprintf("Implemented unique production feature number %d", i)}
	}

	var buf bytes.Buffer
	res := runKBCheck(&buf, kb, nil, bank)
	out := buf.String()

	if res.Unmatched != 0 {
		t.Errorf("Unmatched = %d, want 0", res.Unmatched)
	}
	if len(res.StackIssues) != 2 {
		t.Fatalf("StackIssues = %v, want 2 (project Alpha and bank entry e1)", res.StackIssues)
	}
	if res.Overflow != 4 { // 1 title + (512+3) bullets = 516 chunks -> overflow 4
		t.Errorf("Overflow = %d (ChunkCount=%d), want 4", res.Overflow, res.ChunkCount)
	}
	if !strings.Contains(out, "WARN stack: project Alpha:") {
		t.Errorf("output lacks knowledge.json stack warning:\n%s", out)
	}
	if !strings.Contains(out, "WARN stack: bank entry e1:") {
		t.Errorf("output lacks bank.json stack warning:\n%s", out)
	}
	if !strings.Contains(out, "WARN profile: bank yields 516 chunks, exceeding MaxProfileChunks (512) by 4") {
		t.Errorf("output lacks profile overflow warning:\n%s", out)
	}
}

func TestKBCheckValidStackAndSmallBankPassesCleanly(t *testing.T) {
	kb := map[string]any{
		"projects": []any{
			map[string]any{
				"title": "Beta",
				"stack": "Go, Rust; [Link](https://example.com); 2025-26",
			},
		},
	}
	bank := &Bank{
		Entries: map[string]*BankEntry{
			"e1": {
				Title:   "ML Systems Engineer",
				Stack:   "Go, Rust, CUDA",
				Bullets: []string{"b1"},
			},
		},
		Bullets: map[string]*Bullet{
			"b1": {Text: "Built inference serving runtime in Rust"},
		},
	}

	var buf bytes.Buffer
	res := runKBCheck(&buf, kb, nil, bank)
	if len(res.StackIssues) != 0 || res.Overflow != 0 {
		t.Fatalf("unexpected issues: stack=%v overflow=%d\n%s", res.StackIssues, res.Overflow, buf.String())
	}
}
