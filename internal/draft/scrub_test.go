package draft

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bharathvbcr/Vani/internal/promptscrub"
)

func TestUserMessageDropsContactLinesAndRedactsOwnerHeaders(t *testing.T) {
	const (
		ownerName  = "Zed Quuxington"
		ownerLink  = "github.com/zedquux"
		leakEmail  = "zed.quux@example.invalid"
		leakPhone  = "+1 555 010 0199"
		companyURL = "https://modal.example/careers"
	)

	r := Request{
		Question: "Why do you want to work on inference at Modal, " + ownerName + "?",
		Job: Job{
			Company: "Modal",
			Title:   "Inference Engineer",
			Description: strings.Join([]string{
				"About Modal",
				"Learn more at " + companyURL,
				"Signed in as " + ownerName + " (" + ownerLink + ")",
				"Applicant email: " + leakEmail,
				"Applicant phone: " + leakPhone,
				"About the role",
				"Own LLM inference latency in Go and CUDA.",
			}, "\n"),
		},
		MaxWords: DefaultWords,
	}
	post := excerpt(r.Job.Description, MaxDescriptionRunes)
	sc := promptscrub.New([]string{ownerName, ownerLink, leakEmail, leakPhone})

	msg := userMessage(r, post, true, kb(), "ML inference roles", "", sc)
	for _, forbidden := range []string{ownerName, ownerLink, leakEmail, leakPhone} {
		if strings.Contains(msg, forbidden) {
			t.Errorf("userMessage leaked %q:\n%s", forbidden, msg)
		}
	}
	for _, keep := range []string{companyURL, "Own LLM inference latency in Go and CUDA.", "Company: Modal", "Job title: Inference Engineer"} {
		if !strings.Contains(msg, keep) {
			t.Errorf("userMessage dropped legitimate text %q:\n%s", keep, msg)
		}
	}

	// Contact-shaped company, title, and question are blanked.
	contactReq := Request{
		Question: "Contact " + leakEmail + " about this role?",
		Job: Job{
			Company:     leakEmail,
			Title:       leakPhone,
			Description: "Build systems.\n" + leakEmail,
		},
		MaxWords: DefaultWords,
	}
	cmsg := userMessage(contactReq, excerpt(contactReq.Job.Description, MaxDescriptionRunes), false, kb(), "", "", sc)
	for _, forbidden := range []string{leakEmail, leakPhone, "Company:", "Job title:"} {
		if strings.Contains(cmsg, forbidden) {
			t.Errorf("userMessage did not blank contact field %q:\n%s", forbidden, cmsg)
		}
	}
}

func TestDraftProviderPromptScrubsContactAndHeaderStrings(t *testing.T) {
	const (
		ownerName  = "Zed Quuxington"
		leakEmail  = "zed.quux@example.invalid"
		leakPhone  = "(555) 010-0199"
		companyURL = "https://modal.example/about"
	)
	p := &provider{text: "I want to work on inference at Modal."}
	d, err := New(p, Config{
		Model:         "m",
		TargetSummary: "ML inference roles",
		HeaderStrings: []string{ownerName, leakEmail},
		Timeout:       2 * time.Second,
	}, kb())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Draft(context.Background(), Request{
		Question: "Why Modal?",
		Job: Job{
			Company: "Modal",
			Title:   "Inference Engineer",
			Description: strings.Join([]string{
				"About Modal",
				"Visit " + companyURL,
				"Welcome back, " + ownerName,
				"Email: " + leakEmail,
				"Call: " + leakPhone,
				"Own LLM inference latency.",
			}, "\n"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d provider turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, forbidden := range []string{ownerName, leakEmail, leakPhone} {
		if strings.Contains(sent, forbidden) {
			t.Errorf("outbound Draft prompt leaked %q:\n%s", forbidden, sent)
		}
	}
	for _, keep := range []string{companyURL, "Own LLM inference latency."} {
		if !strings.Contains(sent, keep) {
			t.Errorf("outbound Draft prompt dropped %q:\n%s", keep, sent)
		}
	}
}

func TestAnswerMessageAndAnswerScrubLeakingLabelsOptionsAndPosting(t *testing.T) {
	const (
		ownerName  = "Zed Quuxington"
		leakEmail  = "zed.quux@example.invalid"
		leakPhone  = "+1 555 010 0199"
		companyURL = "https://modal.example/engineering"
	)

	job := Job{
		Company: "Modal",
		Title:   "Backend Engineer",
		Description: strings.Join([]string{
			"Build Python services for customers.",
			"See " + companyURL,
			"Logged in as " + ownerName,
			"Reach applicant at " + leakEmail,
			"Phone " + leakPhone,
		}, "\n"),
	}
	qs := []Question{
		{Label: "How many years have you shipped Python services? (" + leakEmail + ")"},
		{Label: "Have you shipped Python services, " + ownerName + "?", Options: []string{"Yes", leakPhone, ownerName, "No"}},
	}

	p := answerReply(`{"q1":{"answer":"4 years, at Example Labs.","evidence":["e1"]},"q2":{"choice":"Yes","evidence":["e1"]}}`)
	d, err := New(p, Config{
		Model:         "m",
		TargetSummary: "Backend engineering roles",
		HeaderStrings: []string{ownerName, leakEmail},
		Timeout:       2 * time.Second,
	}, answerKB())
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Answer(context.Background(), AnswerRequest{Job: job, Questions: qs})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answers[0].Code != "" || res.Answers[1].Choice != "Yes" {
		t.Fatalf("unexpected answers: %+v", res.Answers)
	}
	if len(p.reqs) != 1 {
		t.Fatalf("got %d provider turns, want 1", len(p.reqs))
	}
	sent := p.reqs[0].Messages[0].Text()
	for _, forbidden := range []string{ownerName, leakEmail, leakPhone} {
		if strings.Contains(sent, forbidden) {
			t.Errorf("outbound Answer prompt leaked %q:\n%s", forbidden, sent)
		}
	}
	for _, keep := range []string{companyURL, `"Yes"`, `"No"`, "Build Python services for customers."} {
		if !strings.Contains(sent, keep) {
			t.Errorf("outbound Answer prompt dropped %q:\n%s", keep, sent)
		}
	}

	// Direct answerMessage check with leaking company and title.
	sc := promptscrub.New([]string{ownerName})
	direct := answerMessage(Job{Company: leakEmail, Title: leakPhone, Description: job.Description}, qs, excerpt(job.Description, MaxDescriptionRunes), answerKB(), "Backend roles", sc)
	for _, forbidden := range []string{ownerName, leakEmail, leakPhone, "Company:", "Job title:"} {
		if strings.Contains(direct, forbidden) {
			t.Errorf("answerMessage leaked %q:\n%s", forbidden, direct)
		}
	}
}
