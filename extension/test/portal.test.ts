import { describe, expect, test } from "bun:test";
import { detectPortal } from "../src/portal";

interface MockNode {
  tag: string;
  attrs: Record<string, string>;
  classes: string[];
  textContent: string;
  src?: string;
  href?: string;
  getAttribute(name: string): string | null;
  classList: { contains(c: string): boolean };
}

function makeDoc(html: string) {
  const nodes: MockNode[] = [];
  const tagRegex = /<([a-zA-Z0-9]+)([^>]*)>/g;
  let match: RegExpExecArray | null;
  while ((match = tagRegex.exec(html)) !== null) {
    if (match[1]!.startsWith("/")) continue;
    const tag = match[1]!.toLowerCase();
    const attrString = match[2]!;
    const start = match.index + match[0].length;
    const closing = `</${tag}>`;
    const end = html.indexOf(closing, start);
    const textContent = end !== -1 ? html.slice(start, end).replace(/<[^>]+>/g, "").trim() : "";
    const attrs: Record<string, string> = {};
    const attrRegex = /([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
    let attrMatch: RegExpExecArray | null;
    while ((attrMatch = attrRegex.exec(attrString)) !== null) {
      const key = attrMatch[1]!.toLowerCase();
      const val = attrMatch[2] ?? attrMatch[3] ?? attrMatch[4] ?? "";
      attrs[key] = val;
    }
    const classList = (attrs["class"] || "").split(/\s+/).filter(Boolean);
    const node: MockNode = {
      tag,
      attrs,
      classes: classList,
      textContent,
      src: attrs["src"] || "",
      href: attrs["href"] || "",
      getAttribute(name: string) {
        return attrs[name.toLowerCase()] ?? null;
      },
      classList: {
        contains(c: string) {
          return classList.includes(c);
        },
      },
    };
    nodes.push(node);
  }

  function matchesOne(node: MockNode, sel: string): boolean {
    const s = sel.trim();
    if (!s) return false;
    if (s.includes(",")) {
      return s.split(",").some(part => matchesOne(node, part));
    }
    if (s.includes("#")) {
      const [t, id] = s.split("#");
      if (t && node.tag !== t.toLowerCase()) return false;
      return node.attrs["id"] === id;
    }
    if (s.startsWith(".")) {
      return node.classList.contains(s.slice(1));
    }
    if (s.includes("[")) {
      const attrMatch = s.match(/\[([a-zA-Z0-9_-]+)(?:(\*?=)['"]?([^'"]*)['"]?)?\]/);
      if (attrMatch) {
        const [, attrName, op, expectedVal] = attrMatch;
        const actualVal = node.getAttribute(attrName!);
        if (actualVal === null) return false;
        if (!op) return true;
        if (op === "=") return actualVal === expectedVal;
        if (op === "*=") return actualVal.includes(expectedVal ?? "");
      }
    }
    if (/^[a-zA-Z0-9]+$/.test(s)) {
      return node.tag === s.toLowerCase();
    }
    return false;
  }

  return {
    querySelector(sel: string) {
      for (const n of nodes) {
        if (matchesOne(n, sel)) return n;
      }
      return null;
    },
    querySelectorAll(sel: string) {
      return nodes.filter(n => matchesOne(n, sel));
    },
  };
}

describe("portal detection & adaptation", () => {
  test("detects Greenhouse portal", () => {
    const doc = makeDoc('<form id="application_form"><input type="text" name="first_name"></form>');
    const p1 = detectPortal(doc, "https://boards.greenhouse.io/acme/jobs/12345");
    expect(p1.id).toBe("greenhouse");
    expect(p1.name).toBe("Greenhouse");
    expect(p1.isATS).toBe(true);

    const docCustom = makeDoc('<div><form id="application_form"></form></div>');
    const p2 = detectPortal(docCustom, "https://careers.company.com/apply");
    expect(p2.id).toBe("greenhouse");

    const docBoard = makeDoc('<div data-qa="greenhouse-job-board"><table class="job-posts--table"><tbody><tr class="job-post"><td><a href="/jobs/1">Dev</a></td></tr></tbody></table></div>');
    const pBoard = detectPortal(docBoard, "https://job-boards.greenhouse.io/anthropic");
    expect(pBoard.id).toBe("greenhouse");
    expect(pBoard.isJobBoard).toBe(true);

    const pEuBoards = detectPortal(doc, "https://boards.eu.greenhouse.io/acme/jobs/67890");
    expect(pEuBoards.id).toBe("greenhouse");
    expect(pEuBoards.isATS).toBe(true);
    expect(pEuBoards.isJobBoard).toBe(false);

    const pEuJobBoards = detectPortal(docBoard, "https://job-boards.eu.greenhouse.io/acme");
    expect(pEuJobBoards.id).toBe("greenhouse");
    expect(pEuJobBoards.isATS).toBe(true);
    expect(pEuJobBoards.isJobBoard).toBe(true);
  });

  test("detects SAP SuccessFactors hosts, embedded iframes, DOM markers, and board vs apply state", () => {
    for (const url of [
      "https://career4.successfactors.com/career?company=acme&career_job_req_id=12345",
      "https://career2.successfactors.eu/career?company=acme&career_job_req_id=12345",
      "https://performancemanager4.sapsf.com/sfcareer/jobreqcareer?jobId=98765&company=acme",
      "https://career5.sapsf.eu/sfcareer/jobreqcareer?jobId=98765&company=acme",
    ]) {
      const p = detectPortal(makeDoc('<form><input type="text" name="firstName"></form>'), url);
      expect(p.id).toBe("successfactors");
      expect(p.isATS).toBe(true);
      expect(p.isMultiStep).toBe(true);
      expect(p.isJobBoard).toBe(false);
      expect(p.tips.length).toBeGreaterThan(0);
    }

    const listing = detectPortal(
      makeDoc('<div><a href="/career?career_job_req_id=101">Engineer</a><a href="/career?career_job_req_id=102">Designer</a></div>'),
      "https://career4.successfactors.com/career?company=acme",
    );
    expect(listing.id).toBe("successfactors");
    expect(listing.isATS).toBe(true);
    expect(listing.isMultiStep).toBe(true);
    expect(listing.isJobBoard).toBe(true);

    // A single posting with no form that links to itself is still a posting, not a board.
    const postingWithAnchor = detectPortal(
      makeDoc('<div><h1>Engineer</h1><a href="/career?company=acme&career_job_req_id=123">Engineer</a></div>'),
      "https://career4.successfactors.com/career?company=acme&career_job_req_id=123",
    );
    expect(postingWithAnchor.id).toBe("successfactors");
    expect(postingWithAnchor.isJobBoard).toBe(false);

    const searchWithForm = detectPortal(
      makeDoc('<form><input type="text" name="q"></form>'),
      "https://career5.sapsf.eu/search?q=engineer",
    );
    expect(searchWithForm.id).toBe("successfactors");
    expect(searchWithForm.isJobBoard).toBe(true);

    const embedded = detectPortal(
      makeDoc('<iframe src="https://performancemanager4.successfactors.com/career?company=acme&career_job_req_id=99"></iframe>'),
      "https://careers.company.com/apply",
    );
    expect(embedded.id).toBe("successfactors");
    expect(embedded.isATS).toBe(true);
    expect(embedded.isMultiStep).toBe(true);
    expect(embedded.isJobBoard).toBe(false);

    const domMarker = detectPortal(
      makeDoc('<div id="career_ns" class="rcmApplication"><input type="file" name="resume"></div>'),
      "https://careers.company.com/jobs/apply",
    );
    expect(domMarker.id).toBe("successfactors");
    expect(domMarker.isATS).toBe(true);
    expect(domMarker.isMultiStep).toBe(true);
    expect(domMarker.isJobBoard).toBe(false);
  });

  test("detects Lever portal", () => {
    const doc = makeDoc('<form class="application-form"><input type="text" name="name"></form>');
    const p = detectPortal(doc, "https://jobs.lever.co/acme/abc-123");
    expect(p.id).toBe("lever");
    expect(p.name).toBe("Lever");
    expect(p.isATS).toBe(true);

    // Real Lever apply pages use <form id="application-form">, which must not be misclassified as Greenhouse.
    const realLever = makeDoc('<form id="application-form"><input type="text" name="name"></form>');
    const pReal = detectPortal(realLever, "https://jobs.lever.co/palantir/6ed76ce8/apply");
    expect(pReal.id).toBe("lever");
    expect(pReal.isJobBoard).toBe(false);
  });

  test("detects Workday portal and extracts multi-step progress", () => {
    const doc = makeDoc(`
      <div data-automation-id="workdayApplication">
        <div data-automation-id="progressStep1" class="step">My Information</div>
        <div data-automation-id="progressStep2" aria-current="step" class="step active">My Experience</div>
        <div data-automation-id="progressStep3" class="step">Application Questions</div>
        <div data-automation-id="progressStep4" class="step">Review</div>
      </div>
    `);
    const p = detectPortal(doc, "https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Engineer_123");
    expect(p.id).toBe("workday");
    expect(p.isATS).toBe(true);
    expect(p.isMultiStep).toBe(true);
    expect(p.stepInfo?.currentStep).toBe(2);
    expect(p.stepInfo?.totalSteps).toBe(4);
    expect(p.stepInfo?.stepName).toBe("My Experience");
  });

  test("Workday search pages are job boards whatever the site is called; posting and apply pages are not", () => {
    const H = "https://utaustin.wd1.myworkdayjobs.com";
    const empty = makeDoc("");
    const board = (path: string) => detectPortal(empty, `${H}${path}`).isJobBoard;
    expect(board("/UTstaff?q=engineer")).toBe(true);
    expect(board("/en-US/UTstaff")).toBe(true);
    expect(board("/en-US/External_Careers")).toBe(true);
    expect(board("/en-US/UTstaff/job/AUSTIN-TX/Forward-Deployed-Engineer_R_1")).toBe(false);
    expect(board("/en-US/UTstaff/details/Forward-Deployed-Engineer_R_1?q=engineer")).toBe(false);
    expect(board("/en-US/UTstaff/job/AUSTIN-TX/Forward-Deployed-Engineer_R_1/apply")).toBe(false);
    expect(board("/en-US/UTstaff/login")).toBe(false);
    // A "search" in a posting's slug is not a search page.
    expect(board("/en-US/UTstaff/details/Search-Engine-Engineer_R_1")).toBe(false);
  });

  test("a Workday page that lists jobTitle anchors is a job board even on a /details/ path", () => {
    const doc = makeDoc('<a data-automation-id="jobTitle" href="/en-US/UTstaff/details/Other_R_2">Other</a>');
    expect(detectPortal(doc, "https://utaustin.wd1.myworkdayjobs.com/en-US/UTstaff/details/Forward-Deployed-Engineer_R_1").isJobBoard).toBe(true);
  });

  test("detects Ashby portal", () => {
    const doc = makeDoc('<div data-ashby-embed></div>');
    const p = detectPortal(doc, "https://jobs.ashbyhq.com/startup/456");
    expect(p.id).toBe("ashby");
    expect(p.name).toBe("Ashby");
    expect(p.isATS).toBe(true);
    expect(p.isJobBoard).toBe(false);

    const boardDoc = makeDoc('<h1 class="ashby-job-board-heading">Open Positions (131)</h1><div class="ashby-job-posting-brief-list"><div class="ashby-job-posting-brief"></div></div>');
    const board = detectPortal(boardDoc, "https://jobs.ashbyhq.com/perplexity");
    expect(board.id).toBe("ashby");
    expect(board.isJobBoard).toBe(true);

    const ssrBoard = detectPortal(makeDoc('<div id="root"></div>'), "https://jobs.ashbyhq.com/perplexity");
    expect(ssrBoard.id).toBe("ashby");
    expect(ssrBoard.isJobBoard).toBe(true);

    const appPage = detectPortal(makeDoc('<div class="ashby-job-posting-heading">Engineer</div>'), "https://jobs.ashbyhq.com/perplexity/5c561bd0/application");
    expect(appPage.id).toBe("ashby");
    expect(appPage.isJobBoard).toBe(false);
  });

  test("detects SmartRecruiters and Taleo", () => {
    const sr = detectPortal(makeDoc(""), "https://jobs.smartrecruiters.com/company/job1");
    expect(sr.id).toBe("smartrecruiters");

    const taleo = detectPortal(makeDoc(""), "https://acme.taleo.net/careersection/jobdetail.ftl");
    expect(taleo.id).toBe("taleo");
  });

  test("detects LinkedIn and Indeed job boards", () => {
    const linkedin = detectPortal(makeDoc(""), "https://www.linkedin.com/jobs/search/?keywords=golang");
    expect(linkedin.id).toBe("linkedin");
    expect(linkedin.isJobBoard).toBe(true);

    const indeed = detectPortal(makeDoc(""), "https://www.indeed.com/jobs?q=software+engineer");
    expect(indeed.id).toBe("indeed");
    expect(indeed.isJobBoard).toBe(true);
  });

  test("detects generic career job board from links", () => {
    const doc = makeDoc(`
      <div>
        <a href="/careers/job-1">Backend Engineer</a>
        <a href="/careers/job-2">Frontend Engineer</a>
        <a href="/careers/job-3">Product Designer</a>
      </div>
    `);
    const p = detectPortal(doc, "https://company.io/careers");
    expect(p.id).toBe("job_board");
    expect(p.isJobBoard).toBe(true);
  });

  test("detects regional Indeed domains and rejects lookalike suffixes", () => {
    for (const url of [
      "https://in.indeed.com/jobs?q=engineer",
      "https://indeed.co.in/jobs?q=engineer",
      "https://uk.indeed.co.uk/viewjob?jk=123",
      "https://indeed.co.jp/jobs?q=go",
    ]) {
      const p = detectPortal(makeDoc(""), url);
      expect(p.id).toBe("indeed");
      expect(p.isJobBoard).toBe(true);
    }

    for (const spoof of [
      "https://linkedin.com.evil.example/jobs/search/",
      "https://indeed.com.evil.example/jobs",
      "https://indeed.co.in.evil.example/jobs",
      "https://greenhouse.io.evil.example/acme",
      "https://lever.co.evil.example/acme",
      "https://ashbyhq.com.evil.example/acme",
      "https://myworkdayjobs.com.evil.example/en-US/Careers",
      "https://smartrecruiters.com.evil.example/acme",
      "https://successfactors.com.evil.example/career",
    ]) {
      const p = detectPortal(makeDoc(""), spoof);
      expect(p.id).not.toBe("linkedin");
      expect(p.id).not.toBe("indeed");
      expect(p.id).not.toBe("greenhouse");
      expect(p.id).not.toBe("lever");
      expect(p.id).not.toBe("ashby");
      expect(p.id).not.toBe("workday");
      expect(p.id).not.toBe("smartrecruiters");
      expect(p.id).not.toBe("successfactors");
    }
  });

  test("store build omits Scrape Jobs prompts and job-board flag on LinkedIn, Indeed, and generic boards", () => {
    const liBoard = detectPortal(makeDoc(""), "https://www.linkedin.com/jobs/search/?keywords=golang", { storeBuild: true });
    expect(liBoard.id).toBe("linkedin");
    expect(liBoard.isJobBoard).toBe(false);
    expect(liBoard.isATS).toBe(false);
    expect(liBoard.tips.join(" ")).not.toContain("Scrape Jobs");

    const liEasyApply = detectPortal(makeDoc('<div class="jobs-easy-apply-modal"></div>'), "https://www.linkedin.com/jobs/view/123/", { storeBuild: true });
    expect(liEasyApply.id).toBe("linkedin");
    expect(liEasyApply.isATS).toBe(true);
    expect(liEasyApply.isJobBoard).toBe(false);
    expect(liEasyApply.tips.join(" ")).not.toContain("Scrape Jobs");

    const indeedBoard = detectPortal(makeDoc(""), "https://www.indeed.com/jobs?q=software+engineer", { storeBuild: true });
    expect(indeedBoard.id).toBe("indeed");
    expect(indeedBoard.isJobBoard).toBe(false);
    expect(indeedBoard.tips.join(" ")).not.toContain("Scrape Jobs");

    const genericBoard = detectPortal(
      makeDoc('<div><a href="/careers/job-1">A</a><a href="/careers/job-2">B</a><a href="/careers/job-3">C</a></div>'),
      "https://company.io/careers",
      { storeBuild: true },
    );
    expect(genericBoard.id).toBe("job_board");
    expect(genericBoard.isJobBoard).toBe(false);
    expect(genericBoard.tips.join(" ")).not.toContain("Scrape Jobs");

    // The direct-install build (no storeBuild) still treats them as boards.
    expect(detectPortal(makeDoc(""), "https://www.linkedin.com/jobs/search/?keywords=golang").isJobBoard).toBe(true);
    expect(detectPortal(makeDoc(""), "https://www.indeed.com/jobs?q=software+engineer").isJobBoard).toBe(true);
  });

  test("extracts stepInfo across SmartRecruiters, Taleo, iCIMS, SuccessFactors, LinkedIn Easy Apply, and generic_ats", () => {
    const srDoc = makeDoc(`
      <div class="application-wizard">
        <div role="progressbar" aria-valuenow="2" aria-valuemax="4"></div>
        <h2>Experience</h2>
        <input type="text" name="company">
      </div>
    `);
    const sr = detectPortal(srDoc, "https://jobs.smartrecruiters.com/Acme/123");
    expect(sr.id).toBe("smartrecruiters");
    expect(sr.stepInfo).toEqual({ currentStep: 2, totalSteps: 4, stepName: "Experience" });

    const taleoDoc = makeDoc(`
      <div id="requisitionDescriptionInterface">
        <ol class="stepper">
          <li class="step">Personal Info</li>
          <li class="step active" aria-current="step">Work History</li>
          <li class="step">Review</li>
        </ol>
      </div>
    `);
    const taleo = detectPortal(taleoDoc, "https://acme.taleo.net/careersection/ex/jobapply.ftl");
    expect(taleo.id).toBe("taleo");
    expect(taleo.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Work History" });

    const icimsDoc = makeDoc(`
      <div class="iCIMS_MainWrapper">
        <span class="iCIMS_stepIndicator">Step 3 of 5</span>
        <h2>Questions</h2>
      </div>
    `);
    const icims = detectPortal(icimsDoc, "https://careers-acme.icims.com/jobs/1234/apply");
    expect(icims.id).toBe("icims");
    expect(icims.stepInfo).toEqual({ currentStep: 3, totalSteps: 5, stepName: "Step 3 of 5" });

    const sfDoc = makeDoc(`
      <div id="career_ns" class="rcmApplication">
        <div class="rcm-step">Profile</div>
        <div class="rcm-step current">Attachments</div>
        <div class="rcm-step">Submit</div>
      </div>
    `);
    const sf = detectPortal(sfDoc, "https://careers.company.com/jobs/apply");
    expect(sf.id).toBe("successfactors");
    expect(sf.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Attachments" });

    const liDoc = makeDoc(`
      <div class="jobs-easy-apply-modal">
        <progress value="2" max="4"></progress>
        <h3>Additional Questions</h3>
      </div>
    `);
    const li = detectPortal(liDoc, "https://www.linkedin.com/jobs/view/123456/");
    expect(li.id).toBe("linkedin");
    expect(li.isMultiStep).toBe(true);
    expect(li.stepInfo).toEqual({ currentStep: 2, totalSteps: 4, stepName: "Additional Questions" });

    const genericDoc = makeDoc(`
      <form class="career-apply">
        <nav aria-label="Progress">
          <span class="wizard-step">Contact</span>
          <span class="wizard-step" aria-current="step">Background</span>
          <span class="wizard-step">Confirm</span>
        </nav>
        <input type="text" name="first_name">
        <input type="email" name="email">
        <input type="file" name="resume">
      </form>
    `);
    const gen = detectPortal(genericDoc, "https://careers.acme.example/apply");
    expect(gen.id).toBe("generic_ats");
    expect(gen.isMultiStep).toBe(true);
    expect(gen.stepInfo).toEqual({ currentStep: 2, totalSteps: 3, stepName: "Background" });
  });
});
