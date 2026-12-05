package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/semantic"
)

// benchOpenCost stands in for the model load a one-shot pays on every call. It is injected, not measured: the
// real load (Tessl, the configured snapshot) is never run by a test.
const benchOpenCost = 100 * time.Millisecond

// BenchmarkAnswersSimilarOneShotVsServe is SYNTHETIC: the fake embedder (semantic.NewFakeEmbedder) and an injected
// open cost of benchOpenCost per model open, for 2 and 48 texts, private (so neither arm is served from the vector
// cache). oneshot is `vani answers similar`'s path (similarOnce: open, answer, close per call); serve is one
// `vani answers serve` process answering request lines, the model opened once before the timed loop. It shows what
// keeping the model open saves per call against this fake, not the real model's numbers.
//
//	go test -run '^$' -bench BenchmarkAnswersSimilarOneShotVsServe -benchtime 10x ./cmd/vani/
func BenchmarkAnswersSimilarOneShotVsServe(b *testing.B) {
	dir := b.TempDir()
	cfgPath, stateDir := filepath.Join(dir, "config.json"), filepath.Join(dir, "state")
	bank := filepath.Join(dir, "bank.json")
	if err := os.WriteFile(bank, []byte(semBank), 0o600); err != nil {
		b.Fatal(err)
	}
	cfg := config.Default()
	cfg.KB.Bank = bank // a snapshot needs a bank to validate; similar never reads it
	cfg.Semantic.Snapshot = filepath.Join(dir, "snapshot")
	if err := config.Save(cfgPath, cfg); err != nil {
		b.Fatal(err)
	}
	old, oldInput := openEmbedder, answersInput
	b.Cleanup(func() { openEmbedder, answersInput = old, oldInput })
	openEmbedder = func(context.Context, config.Config) (semantic.Embedder, func() error, error) {
		time.Sleep(benchOpenCost)
		return semantic.NewFakeEmbedder(256, labelSyn), func() error { return nil }, nil
	}
	e := &env{configPath: cfgPath, stateDir: stateDir, stdout: io.Discard, stderr: io.Discard}
	for _, n := range []int{2, 48} {
		texts := make([]string, n)
		for i := range texts {
			texts[i] = fmt.Sprintf("synthetic question wording %d", i)
		}
		params, err := json.Marshal(map[string]any{"texts": texts, "private": true})
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("oneshot/texts=%d", n), func(b *testing.B) {
			for b.Loop() {
				answersInput = bytes.NewReader(params)
				r, err := e.similarOnce(similarDefaultTimeout)
				if err != nil || !r.Available {
					b.Fatalf("%+v %v", r, err)
				}
			}
		})
		b.Run(fmt.Sprintf("serve/texts=%d", n), func(b *testing.B) {
			pr, pw := io.Pipe()
			outR, outW := io.Pipe()
			s := newAnswersServer(e, similarDefaultTimeout, outW)
			done := make(chan error, 1)
			go func() { done <- s.serve(context.Background(), pr) }()
			sc := bufio.NewScanner(outR)
			sc.Buffer(make([]byte, 1<<20), 16<<20)
			ask := func(id int) {
				fmt.Fprintf(pw, "{\"id\":\"%d\",\"op\":\"similar\",\"params\":%s}\n", id, params)
				if !sc.Scan() {
					b.Fatalf("no response: %v", sc.Err())
				}
				var r answersResponse
				if err := json.Unmarshal(sc.Bytes(), &r); err != nil || !r.OK {
					b.Fatalf("%s %v", sc.Bytes(), err)
				}
			}
			ask(0) // the model opens here, before the timed loop
			id := 1
			for b.Loop() {
				ask(id)
				id++
			}
			pw.Close()
			if err := <-done; err != nil {
				b.Fatal(err)
			}
			outW.Close()
		})
	}
}
