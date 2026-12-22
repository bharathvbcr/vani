package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/bharathvbcr/Manvi/manvi/llm"
	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/config"
	"github.com/bharathvbcr/Vani/internal/jarvisio"
	"github.com/bharathvbcr/Vani/internal/kbsync"
	"github.com/bharathvbcr/Vani/internal/resume"
	"github.com/bharathvbcr/Vani/internal/rkbresume"
)

// `vani resume` builds a resume for one job with rkb, the owner's resume tool
// (internal/rkbresume). rkb renders the owner's own template from the bank and
// the selection in kb.base_selection; DevPrism no longer builds anything, it
// only ranks postings. One bounded model turn on the configured model chooses
// which eligible bullets go on the page; with no provider, no budget or an
// invalid answer the base selection is built instead, and the reply's
// "selection" and "reason" say which. The Vani Apply agent runs it (job kind
// "resume") when the owner accepts the offer to build one for a form that has
// no resume chosen; the extension then binds the PDF to the job page and
// attaches it.
//
// The request may still carry a header (name and contact lines, the owner's
// "Your basics" in Vani Apply: the extension sends it), and it is decoded so an
// older client's request is not refused, but nothing reads it: it is neither
// required nor validated, because rkb prints the header of the base selection
// from the bank. The request's header is never sent to a model, written to a
// file, logged or returned.

const (
	// maxResumeInput caps the request read from stdin: a long posting plus the header.
	maxResumeInput = 128 << 10
	// maxResumePDF is ResumeStore.maxBytes (macos) and MAX_RESUME_BYTES (extension):
	// a larger PDF could not cross Chrome's 1 MiB native-messaging reply.
	maxResumePDF = 512 << 10
)

// Reply codes of `vani resume` (rkbresume's).
const (
	codeRender   = rkbresume.CodeRender
	codeTooLarge = rkbresume.CodeTooLarge
	codePages    = rkbresume.CodePages
)

// resumeInput is where `vani resume` reads its request. Tests replace it.
var resumeInput io.Reader = os.Stdin

// resumeRunner runs rkb for the resume commands; nil is rkbexec.ExecRunner.
// Tests replace it with a fake rkb that renders and fits, apart from
// rkbRunner (kbcmd.go), which the kb commands' tests replace with claims-only
// fakes.
var resumeRunner rkbresume.Runner

// resumeProvider builds the metered provider for the model turn; it is the
// draft path's, so decide.daily_usd.llm caps both together. Tests replace it.
var resumeProvider = func(ctx context.Context, w *wired) (llm.Provider, error) { return draftProvider(ctx, w) }

type resumeRequest struct {
	Job struct {
		Company     string `json:"company"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"job"`
	Header struct {
		Name         string   `json:"name"`
		ContactLines []string `json:"contact_lines"`
	} `json:"header"`
}

// resumeReply is the one JSON object `vani resume` writes.
type resumeReply struct {
	PDF   string `json:"pdf,omitempty"`
	Name  string `json:"name,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
	Pages int    `json:"pages,omitempty"`
	// Selection is "tailored" (the model's choice was built) or "base" (the
	// owner's base selection); Reason says why base. UnverifiedDropped lists
	// bullet ids left off because rkb has not double-verified a figure in them.
	Selection         string   `json:"selection,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	UnverifiedDropped []string `json:"unverified_dropped,omitempty"`
	// Notes are layout flaws accepted on the base selection, as rkb reported them.
	Notes []string `json:"notes,omitempty"`
	Error string   `json:"error,omitempty"`
	Code  string   `json:"code,omitempty"`
}

// codedError carries a reply code with an error message that holds no personal data.
type codedError struct {
	code string
	msg  string
}

func (e *codedError) Error() string { return e.msg }

func coded(code, format string, a ...any) error {
	return &codedError{code: code, msg: fmt.Sprintf(format, a...)}
}

// cmdResume reads one request (JSON) on stdin and writes one reply (JSON) on
// stdout: {"pdf","name","bytes","pages","selection","reason"} or {"error","code"}.
func (e *env) cmdResume(args []string) error {
	fs := e.newFlags("resume")
	if err := parse(fs, args); err != nil {
		return err
	}
	reply, err := e.resumeOnce()
	if err != nil {
		code := "bad_request"
		var ce *codedError
		if errors.As(err, &ce) {
			code = ce.code
		}
		reply = resumeReply{Error: err.Error(), Code: code}
	}
	return e.writeReply(reply, err)
}

func (e *env) resumeOnce() (resumeReply, error) {
	raw, err := io.ReadAll(io.LimitReader(resumeInput, maxResumeInput+1))
	if err != nil {
		return resumeReply{}, coded("bad_request", "resume: read request: %v", err)
	}
	if len(raw) > maxResumeInput {
		return resumeReply{}, coded("bad_request", "resume: request larger than %d bytes", maxResumeInput)
	}
	var req resumeRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return resumeReply{}, coded("bad_request", "resume: request is not a resume request")
	}
	if strings.TrimSpace(req.Job.Description) == "" {
		return resumeReply{}, coded("bad_request", "resume: the request has no job description")
	}

	ctx, cancel := signalContext()
	defer cancel()
	w, err := e.resumeConfig(ctx, true)
	if err != nil {
		return resumeReply{}, err
	}
	rc, vmNote := w.RC, w.VMNote
	// The extension path builds the owner's base when no model can run, saying so in
	// the reply (selection "base", reason).
	rc.AllowBase = true
	res, err := rkbresume.Build(ctx, rc, rkbresume.Request{Company: req.Job.Company, Title: req.Job.Title, Description: req.Job.Description})
	if err != nil {
		var re *rkbresume.Error
		if errors.As(err, &re) {
			return resumeReply{}, &codedError{code: re.Code, msg: re.Msg}
		}
		return resumeReply{}, coded(codeRender, "resume: %v", err)
	}
	r, err := readBuilt(res)
	if err != nil {
		return resumeReply{}, err
	}
	r.Name = resumeFileName(req.Job.Company)
	if vmNote != "" {
		r.Notes = append(r.Notes, vmNote)
	}
	fmt.Fprintf(e.stderr, "vani: resume: %s selection (%d pages)%s\n", r.Selection, r.Pages, reasonSuffix(r.Reason))
	return r, nil
}

// resumeWiring is what every resume command runs rkb with: the rkbresume
// config, the loaded Vani config, and the note about which validator report
// stood in for an unset kb.vm_report ("" when none did).
type resumeWiring struct {
	RC     rkbresume.Config
	Cfg    config.Config
	VMNote string
}

// resumeConfig is the one owner of the rkbresume.Config every resume command
// (`vani resume`, `vani jobs resume ...`) builds: the kb.* keys, the validator
// report, the runner, the PDF cap, the work and lock folders under the state
// dir, and, when withModel, the Opus provider (Provider and NoModel, with
// Model cleared when there is none). The caller sets what differs between
// commands: AllowBase and Deadline. A command that asks no model (show, use,
// render) passes withModel false and so never builds a provider or reads a key.
// Its errors are coded (codeConfig) and hold no personal data.
func (e *env) resumeConfig(ctx context.Context, withModel bool) (resumeWiring, error) {
	cfg, err := e.loadConfig()
	if err != nil {
		return resumeWiring{}, coded(codeConfig, "resume: %v", err)
	}
	if cfg.KB.Bank == "" || cfg.KB.RKB == "" {
		return resumeWiring{}, coded(codeConfig, "resume: kb.bank and kb.rkb are not set in Vani's config, so rkb cannot build a resume")
	}
	vmReport, vmNote, err := resumeVMReport(cfg, time.Now())
	if err != nil {
		return resumeWiring{}, coded(codeConfig, "resume: %v", err)
	}
	jarvisValues, err := loadJarvisContactMap(ctx)
	if err != nil {
		return resumeWiring{}, coded(jarvisio.CodeUnavailable, "resume: %v", err)
	}
	jarvisStrings := jarvisContactStrings(jarvisValues)
	rc := rkbresume.Config{
		RKB: cfg.KB.RKB, CodeRoot: cfg.KB.CodeRoot, Bank: cfg.KB.Bank,
		Selections: cfg.KB.Selections, BaseSelection: cfg.KB.BaseSelection,
		VMReport:          vmReport,
		Runner:            resumeRunner,
		MaxPDF:            maxResumePDF,
		ExtraOwnerStrings: jarvisStrings,
	}
	// Builds are exclusive per state dir, and their temp folders swept.
	rc.WorkDir, rc.LockDir = filepath.Join(e.stateDir, "resumes", ".tmp"), e.stateDir
	rc.ChoiceDir = filepath.Join(e.stateDir, "resumes", ".choices")
	if withModel {
		rc.Model = resumeModelName(cfg)
		rc.Provider, rc.NoModel = e.resumeModel(ctx, cfg, rc.Model, jarvisStrings)
		if rc.Provider == nil {
			rc.Model = ""
		}
	}
	return resumeWiring{RC: rc, Cfg: cfg, VMNote: vmNote}, nil
}

// resumeModelName is the model of the tailoring turn: workflows.resume's when it
// is configured, else config.ResumeModel.
func resumeModelName(cfg config.Config) string {
	return strings.TrimSpace(cfg.ResolveLLMWorkflow(config.WorkflowResume).Model)
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

// resumeModel is the provider for the tailoring turn, or why there is none: a
// resume is then built from the base selection. The provider is the resume
// workflow's (workflows.resume, else anthropic) and must serve and price
// model (resumeModelName), checked before any turn is spent. Nothing about the
// owner reaches the reason.
func (e *env) resumeModel(ctx context.Context, cfg config.Config, model string, jarvisStrings []string) (llm.Provider, string) {
	if !cfg.ResolveLLMWorkflow(config.WorkflowResume).Configured() || model == "" {
		if cfg.LLM.Provider != "" && cfg.LLM.Provider != "anthropic" {
			return nil, "resumes use " + config.ResumeModel + ", which needs llm.provider anthropic; set workflows.resume to use another"
		}
		return nil, "no llm provider is configured"
	}
	w := &wired{cfg: cfg, workflow: config.WorkflowResume, stateDir: e.stateDir, warn: e.stderr, jarvisLoaded: true, jarvisStrings: jarvisStrings}
	p, err := resumeProvider(ctx, w)
	if err != nil {
		fmt.Fprintf(e.stderr, "vani: resume: no model: %v\n", err)
		return nil, "the model provider is not available"
	}
	if _, ok := p.Capability(model); !ok {
		return nil, "the provider does not serve " + model
	}
	if _, _, ok := resumeProviderPrices(p, cfg, model); !ok {
		return nil, "the provider has no price for " + model
	}
	return p, ""
}

// resumeVMReport is the validator report rkb's claims export reads, so figures
// the validator backs count as verified: which bullets may print depends on
// it. kb.vm_report names it; one that is set but missing or unusable is an
// error, never a silent fallback. Unset, it checks rkb's CV folder under
// kb.code_root (career/CurriculumVitae) and the folder holding kb.bank for a
// usable vm_report_full.txt or vm_report.txt, naming the chosen file and any
// skipped unusable candidate in note so the reply never hides the choice. If
// only unusable reports exist on disk, it fails closed rather than dropping
// every validator-backed figure.
func resumeVMReport(cfg config.Config, now time.Time) (path, note string, err error) {
	if p := cfg.KB.VMReport; p != "" {
		if st, serr := os.Stat(p); serr != nil || !st.Mode().IsRegular() {
			return "", "", fmt.Errorf("kb.vm_report %s is not a readable file", filepath.Base(p))
		}
		return p, "", nil
	}
	var dirs []string
	if cfg.KB.CodeRoot != "" {
		dirs = append(dirs, filepath.Join(cfg.KB.CodeRoot, "career", "CurriculumVitae"))
	}
	if cfg.KB.Bank != "" {
		bd := filepath.Dir(cfg.KB.Bank)
		if len(dirs) == 0 || dirs[0] != bd {
			dirs = append(dirs, bd)
		}
	}
	var skipped []string
	var firstBadName, firstBadWhy string
	for _, dir := range dirs {
		for _, name := range []string{"vm_report_full.txt", "vm_report.txt"} {
			p := filepath.Join(dir, name)
			st, serr := os.Stat(p)
			if serr != nil || !st.Mode().IsRegular() {
				continue
			}
			raw, rerr := readVMReportCapped(p, kbsync.MaxClaimsBytes)
			if rerr != nil {
				why := fmt.Sprintf("cannot be read: %v", rerr)
				if firstBadName == "" {
					firstBadName, firstBadWhy = name, why
				}
				skipped = append(skipped, fmt.Sprintf("%s (%s)", name, why))
				continue
			}
			if why := rkbresume.CheckVMReport(raw); why != "" {
				if firstBadName == "" {
					firstBadName, firstBadWhy = name, why
				}
				skipped = append(skipped, fmt.Sprintf("%s (%s)", name, why))
				continue
			}
			note := fmt.Sprintf("kb.vm_report is not set: figures were checked against %s, modified %s ago", name, now.Sub(st.ModTime()).Round(time.Minute))
			if len(skipped) > 0 {
				note += "; skipped unusable " + strings.Join(skipped, "; ")
			}
			return p, note, nil
		}
	}
	if firstBadName != "" {
		return "", "", fmt.Errorf("kb.vm_report is not set and %s is not usable (%s)", firstBadName, firstBadWhy)
	}
	return "", "kb.vm_report is not set and no validator report was found: a figure only the validator backs is left off", nil
}

func readVMReportCapped(path string, max int) ([]byte, error) {
	f, err := atomicfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > max {
		return nil, fmt.Errorf("larger than %d bytes", max)
	}
	return raw, nil
}

// checkBuilt re-checks what the app and the extension rely on of a fitted
// build: the PDF starts with %PDF-, fits the cap, and fits resume.PageBudget
// pages. Every command that keeps or sends a built PDF calls it first.
func checkBuilt(res rkbresume.Result) error {
	pdf := res.PDF
	if len(pdf) == 0 || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		return coded(codeRender, "resume: the built PDF is damaged")
	}
	if len(pdf) > maxResumePDF {
		return coded(codeTooLarge, "resume: the PDF is over %d KB", maxResumePDF>>10)
	}
	if res.Pages <= 0 {
		return coded(codeRender, "resume: no page count for the built PDF")
	}
	if res.Pages > resume.PageBudget {
		return coded(codePages, "resume: the PDF has %d pages, over the %d-page budget", res.Pages, resume.PageBudget)
	}
	return nil
}

// readBuilt turns a built resume into the reply, after checkBuilt.
func readBuilt(res rkbresume.Result) (resumeReply, error) {
	if err := checkBuilt(res); err != nil {
		return resumeReply{}, err
	}
	pdf := res.PDF
	return resumeReply{
		PDF: base64.StdEncoding.EncodeToString(pdf), Bytes: len(pdf), Pages: res.Pages,
		Selection: res.Source, Reason: res.Reason, UnverifiedDropped: res.UnverifiedDropped, Notes: res.Notes,
	}, nil
}

// resumeFileName is the name the page shows for the built PDF: Resume_<Company>.pdf,
// letters and digits joined by underscores, at most 60 runes of company. It never
// holds the owner's name, a path separator or punctuation.
func resumeFileName(company string) string {
	words := strings.FieldsFunc(company, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	s := []rune(strings.Join(words, "_"))
	if len(s) > 60 {
		s = []rune(strings.TrimRight(string(s[:60]), "_"))
	}
	if len(s) == 0 {
		return "Resume.pdf"
	}
	return "Resume_" + string(s) + ".pdf"
}
