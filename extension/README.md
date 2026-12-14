<p align="center">
  <img src="../assets/logo.jpg" alt="Vani Apply Extension Logo" width="128" height="128" style="border-radius: 24px;" />
</p>

# Vani Apply (browser extension)

Remembers your job-application answers and fills the next form. Apply once by hand. Each later
form on any common ATS fills the questions it recognises and marks what to check. **It never
submits.** You review and press Submit yourself (Vani plan §9).

## Install (Chrome or another Chromium browser)

```bash
bun run /Users/bharath/Code/apps/Vani/extension/build.ts
```

Then open `chrome://extensions`, turn on Developer mode, choose **Load unpacked**, and pick
`/Users/bharath/Code/apps/Vani/extension/dist-chrome`. The extension id is fixed by the public key
in `static/chrome-key.json` (`clhaobdmkmapebgnmpcfmakbfakmgfip`), which is the id the Mac app's
native-messaging manifest allows. `dist-safari/` is the same code with a Safari-style manifest
(background `scripts`, no `key`) for the Safari web extension in the Mac app.

## Use

1. Apply as usual. When you press Submit, or Next/Continue on a multi-step form, the answers on the
   page are saved. **Save answers** in the floating panel or the popup saves them at any time.
2. On the next application, press **Fill** (panel or popup, or the shortcut: ⌥⇧F, Option+Shift+F, on a Mac; Alt+Shift+F elsewhere; the panel's chip shows the one this keyboard names, and the browser's own shortcut settings can change it). All three fill every
   frame of the tab, so a form embedded from another site (an iCIMS or Greenhouse frame on a company
   page) is filled from the panel too. Fields with a saved answer are written at once; questions read
   by meaning follow when that check returns (the same check asked again within 10 minutes is answered
   from memory). Each filled field is outlined:
   - **green**: confident (the same field on the same site, the page's `autocomplete` hint, or the
     same question);
   - **yellow**: a reworded question matched fuzzily, a long free-text answer kept as a draft, or a
     choice Fill had to infer: a self-identification "No" or "Yes" written as the form's sentence
     ("No, I am not Hispanic or Latino", "I am not a protected veteran"), a place saved as "City, State"
     written as the one option that begins with it ("City, State, Country"; a bare city that begins
     several options picks none), or an option that shares most but not all of its words with your
     saved one; and a contact basic taken from your saved answers because Jarvis, which is set up here
     and may hold a newer one, could not be asked; and, read by meaning on this Mac (see "By meaning" below), a new
     question matched to one saved answer, or an option your saved choice means but does not say ("Hybrid"
     as "Mix of remote and office"). An option that says the opposite of your answer ("not", "no", "never")
     is never picked for it. Check these.
   A saved answer longer than the field's character limit (`maxlength`) is never written, cut or
   otherwise: the field stays empty, outlined **yellow**, and its tooltip says how long the answer
   is and what the field allows (see Limits).
   Every write is read back after the page settles. A controlled field (React, Angular) that throws
   the value away is written once more, the way typing does, and if it still does not keep it the
   field is reported "manual" ("the page did not keep the value"), never "filled".
   **Undo fill** in the panel puts back what the last Fill changed, but only in fields that still
   hold what Fill wrote: anything you edited since stays as you left it.
   Answers that go out of date are not trusted for ever: a start date or timeline saved more than
   21 days ago, a salary expectation more than 90 days ago and a work location more than 180 days
   ago fill yellow, with the age in the tooltip; a start date, deadline or "today's date" that has
   already gone by is not filled at all.
   Fields you have already typed into are left alone, unless you tick "overwrite typed values".
   Search-as-you-type fields are left alone unless you tick "type into search fields". The setting
   is kept, and the panel's Fill, the Fill shortcut (⌥⇧F) and Review's Apply use it too. A search box Fill left
   empty because it shows its choices only once something is typed says so in the panel, and Fill
   remembers that for the browser session (per site and field, up to 500) so the next Fill does not
   wait for a list that never opens. One exception to the default: "Type my city into location
   search boxes" (on by default, its own popup tick) types your saved city, and only that, into a
   search box that asks where you live (Greenhouse's Location (City), Ashby's Location, "Current
   location", "Where are you located?", "City"); the option it picks fills yellow, and the box is
   cleared again if no option matches. Boxes about somewhere else ("Preferred location", "Work
   location", "Office location", relocation questions) stay manual. The remembered search boxes
   are kept in the browser's local storage (site and field id only, no answers) for 14 days.
   The other exception is Workday's search-and-pick prompts ("How Did You Hear About Us?", "Field of
   Study", "Type to Add Skills"; see "Workday prompts" below): their list is virtualised, so the only
   way to a choice is to search, and they are typed whatever this setting says.
   Questions it hasn't seen are left blank. Answer them, and they're saved for next time.
   **Your basics** in the popup (first and last name, email, phone, city, country, LinkedIn, GitHub,
   website) fills those on the very first form. Its **Skills** box takes your skills comma-separated
   ("Go, Rust, SQL"); each is saved as its own value, so a chip picker such as Workday's "Type to Add
   Skills" adds every one (searching for each and picking the option it finds), a checkbox list ticks
   those it offers, and a plain "Skills" text box gets them joined. Only a question that is just a
   request for skills reads as this list: "How many years have you used these skills?" does not. They are kept in Jarvis's contact store when the
   Mac app can reach Jarvis; when it cannot (Safari, or no Jarvis set up) they are saved as ordinary
   answers instead, under the keys a form's `autocomplete` or question resolves to, and the popup
   says so. Fill reads a contact from Jarvis first and, when Jarvis cannot be asked, from your saved
   answers: green when no Jarvis is set up (they are the only copy), yellow when Jarvis is set up or
   was given your contacts (it may hold a newer one); with neither, the field is left empty as "not
   run", never guessed. A contact Jarvis supplies for a dropdown or search picker is chosen as one of
   its options, like a saved answer. A form's "Location (City)", "City of residence" or "Location
   (State)" is the same basic as City or State, so your latest answer to it wins over an older one
   saved under that wording; a value saved as several parts ("City, State, Country", from a location
   picker) answers only its own question, never a plain City or State field. The section opens by itself while no first name or email is saved. Below them are the
   **questions most forms ask** (`src/intents.ts`): authorized to work, visa sponsorship, relocation,
   working in person, interviewed or applied before, earliest start date, deadlines or timeline,
   how you heard, salary expectations, where you'll work from (the "address from which you plan on
   working" question), the AI-use policy and the arbitration agreement. One answer fills every wording of the
   question ("Do you require visa sponsorship?", "Will you now or in the future require
   sponsorship…?"), confidently (green), and a question you answered on a form shows in its box.
   An exact wording you answered by hand still wins over the general answer; among wordings the
   latest answer wins. A label that reads as two of them (authorized to work *without*
   sponsorship: opposite answers) fills from neither. The AI-policy and arbitration answers always
   fill yellow, to read, and arbitration stays empty until you choose "I agree" (a legal waiver is
   your call): then "I agree" takes the one acknowledgement each form offers ("I will read the
   arbitration agreement below.", "I understand and agree…"), never a refusal. With self-ID turned on, gender, Hispanic/Latino, race, veteran and disability get boxes
   too, and a saved "Decline to self-identify" takes each form's own decline option ("I don't wish to
   answer", "I do not want to answer").
   Not offered, on purpose: other legal agreements and consents, and why-this-company essays (below).
3. In the popup you can:
   - Track form readiness at a glance with the **visual coverage meter** (confident, review, new).
   - Switch between **Page & Fill**, **Your Basics**, **Saved Answers**, and **Settings & Data** tabs.
   - Add new custom answers directly with the **+ Add answer** modal.
   - Edit saved answers in an **interactive dialog** (with multiline text and review flag toggle) instead of browser prompts.
   - Filter answers by category chip (**All**, **Contact**, **Work**, **Needs Review**, **Self-ID**) and sort by recency, alphabet, or fill count.
   - Copy any saved answer to clipboard with one click.
   - Clear green/yellow field highlights once reviewed via **Clear marks**.
   - Manage site exclusions, voluntary self-ID capture, and export/import the bank as JSON.
4. On the page:
   - The floating panel keeps clear of the page's own controls. It measures itself against the buttons and fields in view and against fixed or sticky bars that lie along the top or bottom edge of the viewport (a sticky footer in the middle of the viewport, as Workday's is, is not a bar), and stays in the bottom right (just above such a bar) unless it covers a primary action: a button reading Next, Continue, Save and Continue, Submit, Review, Apply or Finish, a submit input, or one of Workday's own page-footer or bottom-navigation buttons (a link is never primary by its wording). Any overlap of a primary action past 1 px of rounding counts. Then it goes to a corner that covers none, preferring the one that covers the fewest other controls; buttons and fields alone never move it. It re-checks on page changes and a slow timer, and on scroll and resize at most every 0.25 s (with one more look when the scrolling stops), moves at most about every 0.4 s, and looks at every button for primary wording (the examined-element bound counts on-screen elements only). A host the page removes stops its own observers and timer. Nothing here takes keyboard focus, except that when the panel folds itself while a button of the panel has focus, the focus moves to its expand button instead of falling to the page.
   - The floating panel is **draggable** to any comfortable position on screen. A position you dragged to is yours: it is never moved. If it sits on top of a primary action, the panel folds to its compact pill for as long as it does (a temporary fold: your minimised state is untouched; a fold waits only while you are typing in a box of the panel); the pill then stays at the spot you dragged it to, and a pill the kit placed moves to a corner it clears. Click the pill's button to expand it anyway, and it stays open.
   - Click the minimise button (`—`) or press **Escape** inside the panel to collapse it to a compact pill (name, portal badge, **Fill**, expand and close) at the dock's edge, so it covers as little as possible; click again to restore the full width. Escape in the panel is the panel's (the page's bubbling handlers do not get it, and focus moves to the expand button); a page that listens for keys in the capture phase on the window still sees it first, which the kit cannot prevent.
   - The pill's **Fill** fills the form without expanding the panel (the same person-only click as the panel's Fill; a page script cannot press it). It shows only while the panel is folded.
   - Hover over any outlined field to see an **in-page tooltip** explaining why it matched and its confidence.
   - Generated and suggested drafts include a **Copy** button to copy drafts to clipboard directly.

### The resume for each job

Each job gets its own resume. On a job's application page, open the popup and use **Resume for
this job → Choose PDF** (at most 512 KB). The Vani Apply Mac app keeps a copy in its App Group
folder, keyed by the page's address (the reduced URL Mark Applied uses; on Workday one key per
posting, so its `/job/`, `/en-US/…/job/`, `/details/` and `/apply/…` routes share one resume), so
Chrome and Safari read the same file. A resume chosen before that, under a Workday page's old
address, is still found on that same route and moves to the new key when you choose again; one chosen
on a different route than the page you are on is not found until you choose it again. On **Fill**, the file input that reads as a resume (Resume/CV, Résumé, CV, or a
`resume` name) gets that PDF through the browser's drag-and-drop API and is outlined **yellow**,
with the file name in its tooltip: check it is the version for this job. A cover-letter,
"other attachments", transcript or portfolio box never gets it, and neither does a box that reads a resume instead of
holding one (Ashby's "Autofill from resume": attaching there would run Ashby's parser over the fields Fill just wrote).
The form check counts an upload you made yourself (a real file choice) as attached even when the page then clears the
file input after sending the file itself, as Ashby's submit rows do; a script's fake change event does not count.

**Workday's Resume/CV and Cover Letter** (My Experience) hide the file input (no client rects) behind a visible "Select files" button inside
`attachments-FileUpload` / `file-upload-drop-zone` (read live, 2026-12-04, nothing uploaded). An input in such a widget counts as
seen only when its section's label reads as the resume/CV or a cover letter (another hidden Workday upload, such as a transcript, stays
unseen and gets no row); it is labelled by the section and filled like any other resume or letter box, including the "Attach <file>"
offer. Workday takes the file as a request to its server, so the input proves nothing there. The upload counts as attached when the
widget shows the exact item (`data-automation-id="file-upload-item"`) or a looser sign (a new element with an automation id, or a new
delete/remove button; never the file's name), within 8 s and never past the Fill's deadline; the wait is off the rounds' clock. If
nothing shows but the input still holds the file, it was sent and is **yellow with a doubt** ("check the upload", a `check` row in
the report): it is not emptied and not called refused. Only an input the page emptied with nothing new shown is "the page did not take
the file". Vani remembers what it sent to a widget on this page (origin and path, per section) and never sends again while that
stands, so a later Fill and the offer's overwrite cannot upload twice; the memory is dropped when the page changes, when the page
refused the file, or when the widget showed the file and the person then deleted it. A widget that shows a file is left alone even
for the offer's attach. Undo and the Workday entries code never touch these sections. The item's markup and whether Workday empties
the input afterwards are inferred, not read, and whether attaching on My Experience starts Workday's own resume parser over the
fields Fill wrote is unverified (an Ashby-style autofill box is refused by name, this one is not).

There is no default resume. A job with none chosen gets no file, and Fill says why: no resume
chosen for this job, the Mac app isn't reachable (the resume lives only there), the stored copy is
missing or damaged, or the page did not take the file. The PDF goes from the Mac app to the tab
being filled and nowhere else. Its name is never written to the activity log.

When Fill leaves the resume box empty because none is chosen, a bar (bottom left) offers
**Build and attach**, **Choose PDF…** or **Not now**, and, when the Mac app holds a resume you chose for
any other job, **Attach <file name> (chosen <date>)** as the first button. Nothing happens without a click.
- **Attach <file name> (chosen <date>)** is one click for the most recently chosen resume. The bar
  says it was chosen for another job and was not made for this posting. The click binds that PDF to
  this job in the Mac app (so later steps and a re-fill of the same job attach it without asking) and attaches it, outlined
  yellow, with **View resume** to check it. The Mac app answers `resumeRecent` with the file name and date
  only (no bytes, no job address) and `resumeUseRecent` with the same reply as `resumeGet`; the job is always
  the page's own address from the browser, never one the page names. With nothing chosen anywhere, the bar is unchanged.
- **Build and attach** first asks Vani whether it tracks this posting. A tracked posting is built
  as the next saved version of that job's resume (`vani jobs resume build`, then `use`: the same
  builder the Mac app's Resume Studio uses), and the bar names the version. Any other page is built
  from the page's own text by the stateless `vani resume` and is not saved as a version; the bar
  says so, and says when Vani could not be asked. Either way the agent runs `vani`, which builds the resume with
  rkb, your resume tool, in your own template: the base selection (`kb.base_selection`) with the
  bullets that suit this posting, two pages, every bullet one that passed `kbsync.Eligible` and
  whose figures rkb has double-verified. DevPrism builds nothing. When the model can be asked
  (a configured provider, today's budget left) it chooses the bullets; otherwise, or when its
  answer is refused, the base selection is built as you wrote it. The header is the base
  selection's own, from rkb's bank: "Your basics" is neither needed nor sent. An untracked page
  must publish its job description (JSON-LD, as Greenhouse, Lever and Ashby do); a tracked
  one uses the text Vani already holds. Vani's config must
  name `kb.bank`, `kb.rkb`, `kb.selections` and `kb.base_selection` (docs/RUNTIME.md, "Building
  a resume"), and Chrome and poppler must be installed; without them the bar shows Vani's
  reason. Open the PDF before you submit.
- **Choose PDF…** opens a file picker for a PDF you already have.

Either way the PDF is saved for this job, as if chosen in the popup, and attached now, outlined
yellow. The next Fill on this job attaches it without asking.

### Live help for new questions

Click the panel's status line to list the questions on the page that have no saved answer. For
each one:

- **Use: …** buttons offer your saved answers to *similar* questions, which are too different to
  fill automatically. One click fills that answer, outlined yellow. No model is involved, and
  nothing leaves the browser.
- **Suggest** (panel button, with the Vani Apply Mac app and its agent running) handles the whole
  page in one click. It sends the new free-text questions (labels and field type only, never a
  value or a saved answer) and the posting to `vani suggest`:
  - A decision model sorts each question as an essay, a fact about you, work authorization, an
    agreement, self-identification or other: first Apple's on-device model (`vani-fm`, the
    question label and field type only, free; skipped on a Mac without Apple Intelligence or when
    it declines), then the configured OpenRouter model, then Claude.
  - Claude, through Manvi, drafts the essays: three that succeed per page, with at most two more
    attempts for failures. A draft is sized to the field's character limit (`max_chars`); a field
    under 260 characters is a short answer and is left to you. A draft that names a figure,
    credential or acronym nothing backs gets one rewrite naming it, then is refused if it still
    does. Each draft is inserted yellow, for review, into a field that is still empty.
  - Suggest is not started when the page has no job description (under 40 characters).
  - Each run appends counts only (category, status, code, backend, timings; never a question, a
    draft or the posting) to `state/suggest/outcomes.jsonl`, so the success rate can be read.
  - Every other question is listed with the reason it is left to you.
  - Visa/sponsorship, consent and self-identification labels are pinned by a fixed rule, so no
    model is ever asked about them. The one exception is a plain essay prompt that only the broad
    consent rule flags ("Describe a time a teammate didn't agree with you"): it is read and drafted
    like any essay, by Suggest and by Draft alike (`draft.NeverDrafted`).
  - Short factual questions ("Years of experience with Kubernetes", "Current title") and
    single-choice questions (a select or radio group, 2 to 50 options, that your saved answers do not
    cover) are answered from your knowledge base in one Claude turn per page, at most 15: the turn
    sees the posting, your eligible knowledge-base bullets and the questions with their options,
    never your saved answers, contact details or work authorization. Each answer must cite a bullet
    and pass the same grounding check as a draft; a chosen option must be one the field offers. A
    factual answer is inserted and a choice is selected **yellow**, and both are saved for review,
    never as confident answers. A question your knowledge base does not answer says so. Multi-selects,
    checkboxes and search-as-you-type pickers are never sent; nor are work authorization,
    self-identification and agreements.
  - With a Vani older than the extension (it refuses the newer request), Suggest sends the older
    request once and says to reinstall Vani.
  - It runs as a job in the Vani Apply agent: the extension starts it, then polls every 2 s for up
    to about 6 minutes. This works the same in Safari and Chrome. A poll the host could not answer
    is tried again (backing off to 16 s) within that bound, and a job the agent no longer knows says
    so, rather than "the agent isn't running".
- **Draft** (free-text fields of 260 characters or more, with the Vani Apply Mac app installed) asks the Mac app to
  draft an answer from the job description on the page. The request carries only the question
  label and the posting (company, title, description), never your saved answers or what you
  typed. The draft appears in the panel to edit. **Insert for review** puts it in the field,
  outlined yellow. It never overwrites text you typed unless you click again to confirm, and only
  one draft runs at a time. A kept draft is saved for review, so it is never filled as a confident
  answer later, however short it is. In Safari, the draft runs as a job in the Vani Apply agent,
  because Safari's sandboxed extension cannot start `vani` itself.
  Failures say why: the budget is spent, the Mac app isn't reachable, no key is configured, or the
  draft timed out.

#### Review with Claude Code, Antigravity or Manvi

**Review** (panel button, with the Vani Apply Mac app and its agent running) asks an AI provider to
check the whole form after Fill and to fix what Fill got wrong. Choose the provider in the popup,
**Settings & Data > AI review provider**: Vani's default (Vani's config), Claude Code (your
Claude login), Antigravity (your Google login), or Manvi (Vani's configured model, metered by its
daily cap). The choice is kept in this browser only, and its name shows in the button's tooltip and
in the status line.

- **What it sends** (to `vani autofill`, then to the provider you chose): the page's questions
  with their options and character limits (a single checkbox as "yes"/"no"; a dropdown that lists
  its options only when opened is opened first, briefly and without choosing anything, to read
  them: at most 40 such dropdowns and 6 seconds per Review; one that still shows none, such as a
  search box, is marked so, and may only take a saved answer's text as it is), the
  page's `autocomplete` and name hints, the value each field holds now, how Fill handled each
  one (filled and sure, filled for review, left empty and why, or typed by you), the posting
  (company, title, description, and the page address without its query or fragment), **and your
  saved answers**. Unlike Suggest and Draft, Review sends saved answers to the provider, **but withholds
  personal values** (by pattern and word checks with known gaps: docs/RUNTIME.md, "Reviewing a
  filled form"): an answer that is a name, contact detail (email, phone, address and its
  parts, LinkedIn, GitHub or website) or work authorization (authorised to work, sponsorship,
  visa or citizenship) goes as its question wording only, and a field holding such a value goes
  without it. A question or option that contains your saved name or contact detail is left out,
  and a typed answer that contains one goes without its value. The provider can still choose such an answer for a field by naming it, and the
  extension fills the saved value itself; it cannot build one (a full name from first and last).
  Self-identification answers are treated the same way when that setting is on. Secret fields and answers (passwords, ID and card numbers, date of birth and the
  rest of "Never stored or filled" below) are never sent. Self-identification questions and
  answers are sent only when that setting is on. File, password and hidden fields are never sent,
  and "why this company" essays are left to Draft. A review answer saved for another posting is
  not sent, as Fill does not fill it here either. At most 150 fields and 500 saved answers go
  (the newest), and the whole request stays under 768 KB; when something had to be left out the
  status line says how many.
- **Preview, then apply.** Nothing changes on the page until you say so. The panel list shows
  "<Provider> reviewed N fields: S changes, F flagged, K kept, M not mentioned", and names required
  fields that are still empty and that nothing set or flagged. Each change shows the question,
  the field's value as it is now and the proposed one, why, whether it was copied "from your answers" or
  "built from your answers" (a full name from first and last name, say), and "sure" or "check".
  **Apply** writes one; **Apply all changes** writes the choices and the exact copies of saved
  answers, and leaves text the AI wrote itself for you to read and Apply one by one. When an applied
  value is one of your saved answers copied as it is, Submit adds this question's wording to that
  answer, so the next form that asks it this way is filled by **Fill** with no review. A flagged field has **Show field**,
  which scrolls to it. A change is written only into a field that is empty or still holds exactly
  what Fill wrote, never over something you typed (the row says so), and it is outlined yellow
  with "AI review (<provider>): <reason>" in its tooltip. When the field then shows something
  other than the proposal (a list that settled on another option), the row says to check it and the
  value is saved for review only. **Undo fill** puts back what the last Apply wrote, and it is no
  longer saved with the form. The extension checks the reply again before showing it: a proposal for a field it
  did not send, an option the field does not have, or text longer than the field allows is not
  used, and the list says why.
- **What it saves for next time.** A value copied as it is from one of your saved answers, that
  the provider is sure of, is saved under this question's wording like an answer you gave, so the
  same question fills by itself (green) next time. Anything built from your answers, or marked
  "check", is saved for review only (it fills yellow, on any posting), under this question's own
  wording: it never replaces an answer you gave, and when one of your answers already answers this
  question (the same wording, or the same question in other words, such as a salary or a contact
  detail) it is not saved at all. Your click on Apply counts as answering the
  field, so the value is saved with the rest of the form when you submit, go to the next step or
  press **Save**, like an answer you typed; edit it before then and your edit is what is saved.
- **Failures say why:** the provider is not installed on this Mac, is not logged in (run it once
  in Terminal and log in), took too long (Review waits about 3.5 minutes), or did not answer in
  the expected format. Nothing is written in any of these cases.

### The relevance badge: Vani's row or an estimate

The score pill on a job page is one of two different numbers, and its label says which.

- **Relevance (Vani's row).** When the page's posting is in Vani's ledger, the extension asks the
  Mac app for Vani's own jobs row (`jobRow`, `src/jobrow.ts`; one answer is kept for a minute per
  URL). The pill then shows the row's age-free relevance and fit, with the priority in the label
  (for example "Strong fit (priority 62)"). This is the number the Jobs tab and the digest rank by.
- **Estimate.** A posting Vani has not read (not in the ledger, no Mac app, or a `vani` too old to
  answer) is scored in the page from its text against your bank's target profile
  (`src/relevance.ts`, a heuristic that falls back to a generic profile). It is labelled "Estimate"
  and is not the ranking: it can differ from the row Vani gives the same posting once it has read
  it. A row Vani has but cannot be read says why next to the estimate instead of passing the estimate
  off as Vani's.

### Searching LinkedIn, Glassdoor and Naukri

The Job Scraper tab has a job-site search with a job title, a location and one button per site
(`src/jobsites.ts`). It starts from the first target title you saved and your preferred location.
A click opens that site's own search in a new tab. Vani reads nothing from it; you search there
yourself. Each site's terms forbid automated reading:

- LinkedIn's User Agreement §8.2 names browser plugins and add-ons that scrape.
- Naukri's terms forbid "automated means to crawl and/or scrape".
- Glassdoor's terms forbid robots, spiders and data-mining tools.

On Glassdoor and Naukri pages the extension shows the site's badge, and Scrape and Crawl refuse
with that reason. The content script does not read the posting's text there, so nothing is rated
or sent to Vani. Filling a form still works. LinkedIn's existing Scrape reader is kept by the
owner's choice (2026-11-17), so on LinkedIn the user carries the §8.2 risk.

The search URLs follow how each site writes its own address bar, as third parties describe it. The
sites publish no documentation for them:

- LinkedIn: `keywords`, `location`.
- Glassdoor: `sc.keyword`. No location is sent, because its text location is reported to be
  ignored. Set the location on the site.
- Naukri: the keyword and city in the path, with `k`.

### Crawling a whole listing into Vani

In the scrape drawer, **Crawl all pages → Vani** reads every page of the listing you are on, not
just the one on screen, and sends the jobs to Vani the way **Save to Vani** does (`ingestJobs`,
every job, in batches of at most 200; `src/crawlrun.ts`, `src/crawler.ts`). Progress shows under the button,
**Stop** ends the crawl and sends nothing, and the last line says what was read, what was left out
and what Vani answered.

- **Workday boards** are read through the board's own listing API, same-origin from the page, so
  no host permission is added. Both hosts are read: `{tenant}.wd{N}.myworkdayjobs.com/{site}` and
  the shared `wd{N}.myworkdaysite.com/recruiting/{tenant}/{site}`, whose tenant is the path's
  (the same board `vani jobs ingest` derives from the page). That API serves at most 2000 rows of one query and then serves page
  1 again, so a bigger board is split by one of its own facets. Vani analyses the description it
  is sent and fetches none, so the crawl reads the descriptions of the 200 most relevant jobs
  (ranked against your bank's target profile). Each description is trimmed to the 4000-byte ingest
  bound, starting where the role is described. The jobs it did not fetch are counted, not sent.
- **Other listings** are walked through their own "Next" or "Load more" control. A `rel=next` or
  next link is fetched and parsed only when it stays on the same listing: the same origin and path,
  and the same query apart from paging parameters. Anything else is reported and not followed. The
  tab never navigates.
- **Nothing is cut in silence.** One page is read up to 2000 jobs (`MAX_PAGE_JOB_LINKS`), whether it
  lists them as links (Anthropic's careers page: 669 on one page) or as JSON-LD; jobs past that are
  counted and named in the drawer, the popup and the crawl's last line, and such a walk is never
  reported complete. A page whose structured data marks up a few featured roles still has its job
  cards read. A paged Greenhouse board says how many jobs the board lists (`jobPosts.total`, e.g. 669
  where a page shows 50), and a walk that ends short of that count is reported incomplete. A Workday
  answer with more rows than one answer is read for is named, not cut. A TalentBrew search (Citi)
  says how many results it has (`section#search-results`'s `data-total-job-results`, e.g. 3116 where a
  page shows 15).
- **Navigation is not a job.** A pager control (Next, Previous, Show more jobs) is never a job, and a
  board reader's link back to the listing itself that names no posting is left out (ServiceNow's skip
  link). When at least 3 of a page's job links, and more than half, name a posting (a number, a UUID,
  or a job parameter such as `gh_jid`), the link reader leaves out the ones that do not, and the
  drawer and popup say how many: on Citi's search, Saved Jobs, the early-career programme pages and
  the talent-network forms. Without such a majority every link is kept, so a board whose postings carry
  no number, or a narrow search with fewer postings than site links, is read as before.
  - Checked on saved copies of four real boards in Chrome (2026-11-12): Anthropic's careers page
    669 of 669, OpenAI on Ashby 828 of 828, Shield AI on Lever 660 of 660, and Anthropic's Greenhouse
    board 50 shown with 669 reported; plus `bun test`. Navigation checked on six saved boards
    (2026-11-12): those four, Citi's search (15 of 15 postings, 10 links left out, 3116 reported) and
    ServiceNow on SmartRecruiters (20 of 20, its two controls left out); no posting was left out.
    Not checked: the drawer and popup wording in the loaded extension, and boards that build their
    list in the browser (Gem, Workable, Rippling's careers page, AMD on Jibe), which a saved page
    cannot show.
- **Bounds:** 600 requests, 3 in flight, a 250 ms pause before each, 15 s per request, a 4 MiB
  body, 15 minutes per Workday crawl, 50 pages or 2000 jobs per page walk. Eight descriptions
  failing in a row end the description phase. The crawl reports itself complete only when the
  board's own count (two of its facets agreeing) was reached and nothing was left out.
- **Batches** close at 200 jobs or 800 KiB, whichever comes first. The size is counted the way the
  Mac host measures its 1 MiB bound, with every `/` escaped. A live 200-job NVIDIA batch was 749 KB.
  **Save to Vani** (drawer and popup) sends through the same batches (`sendScrape`), so a 669-job
  page goes as four messages, not as 200 with the rest left behind; it shows which jobs are in flight,
  and the popup has to stay open until the last batch (closing it ends the batches after the one in
  flight). A send is reported ok only when no batch failed. Checked with `bun test` against a fake
  host (2026-11-12). Not checked: multi-batch Save into the real Mac host, and the popup and drawer
  wiring in the loaded extension. The host side names each spooled batch by time and random bytes, and
  `vani` drains 50 a time, so back-to-back batches are not expected to collide (read, not run).
- **A Workday URL cut to fit is named.** More than 20 filters, more than 200 values in one filter, or
  a search over 200 characters is cut, which changes the listing the crawl reads, so the crawl names
  the cut and is not complete.
- **Saving the search:** a Workday board with more than 5,000 jobs is not saved as a daily search,
  because the daemon's Workday adapter (`workday.MaxPostings` for a board with no `max_postings`)
  refuses a board that size on every run. The status line says so. Narrow the board with a search
  or filter, then crawl again to save it.
- **Checked, and not checked.**
  - Checked: the crawl code against NVIDIA's live board (2753 of 2753 jobs listed, descriptions
    read), the same-origin listing and detail requests from inside the real careers page, and
    `bun test`.
  - Loaded in a real Chrome: the drawer button, progress, Stop, an NVIDIA crawl and a Greenhouse
    pager all reached the native host. An app whose bundled `vani` predates `jobs ingest` refuses
    the batch; a current `vani` queued it.
  - **Not checked:** saving a daily search from the extension.

### Marking a job Applied

When you press **Submit** (or **Send application**) on a page that is one of the postings Vani
tracks, the extension offers to mark it Applied in the Vani Apply Jobs tab: a small bar at the top
right asks "Did your application go through? Mark … as Applied in Vani?" with **Mark Applied** and
**Not now**. **It never marks without that click.**

- Only a final Submit counts. Next, Continue, Save, Review, "Review and submit" and Apply do not.
- The page is matched on scheme, host and path against each posting's link and apply link
  (`vani jobs find`). The query and fragment are dropped in the browser before anything is sent,
  so tokens in them never reach the Mac app, except the few parameters that name a job (`gh_jid`,
  `jid`, `job_id`, `jobid`, `req_id`, with a plain identifier as the value): Greenhouse boards on
  a company's own careers page tell postings apart by `gh_jid`. A Greenhouse embedded form
  (`boards.greenhouse.io/embed/job_app?for=…&token=…`) is the posting it embeds, and
  `job-boards.greenhouse.io` is the same site as `boards.greenhouse.io`. When no link matches
  exactly, an application sub-page (`…/apply`, `…/application`, Workday's `…/apply/applyManually`)
  is matched to the posting it belongs to. A page that two postings share is not guessed at and
  gets no offer; neither does a job already marked Applied.
- Many boards load a confirmation page after Submit. The question follows you there: the background
  worker keeps it for the tab for 10 minutes in `chrome.storage.session` (so a stopped worker still
  has it; where that API is missing it is held in memory only), and the toolbar button shows "✓?"
  on that tab. If the confirmation page is on a host the extension does not run on, the bar
  does not appear; open the popup instead.
- **The popup does the same on any site.** Opening it on a page Vani tracks (the popup may read the
  active tab's address) shows "Tracked job on this page: … Mark Applied / Not now", whether or not a
  content script runs there. That is also the way in on a company careers page the extension does not
  watch for Submit. Opening the popup sends the page's address, reduced as above, to the Mac app
  (local, not logged).
- Chrome through the native host, and Safari through the Vani Apply agent (the same `jobFind` and
  `jobMark` ops over XPC, since Safari's sandboxed extension cannot start `vani`). Unreachable app,
  untracked page: the extension stays silent.
- A form inside a frame (a Greenhouse embed on a company page) asks the top frame to show the
  question, and shows it inside the frame only if the top frame has no content script. The frame's
  own address is tried first, then the tab's, where the browser gives it.
- Submit is detected from the click on a button labelled Submit / Send application, which also
  covers Enter in a field and keyboard activation (the browser clicks the button). A form submitted
  by script with no such button gives no offer.

It runs automatically on Greenhouse, Lever, Ashby, Workday, SmartRecruiters, Workable, iCIMS,
BambooHR and Jobvite pages. On any other site, open the popup: it runs on that page for that click
only (`activeTab`).

## How a second form gets faster

```mermaid
flowchart TD
    subgraph Capture["1. Form Discovery & Field Extraction"]
        INPUT["Form Input Element"]
        LABEL["Extract Label / Prompt\n(ARIA, <label>, legend, container)"]
        CLASS["Classifier & Normalizer\n(normalizeLabel, classify)"]
        FILTER{"Secret Filter\nCheck"}
        REJECT["Drop & Count\n(Password, SSN, Card, DOB)"]

        INPUT --> LABEL --> CLASS --> FILTER
        FILTER -->|Sensitive / Secret| REJECT
    end

    subgraph Matching["2. Multi-Tier Resolution Strategy"]
        FILTER -->|Safe Question| TIER1{"1. Same Field\non Same Site?"}
        TIER1 -->|Yes| CONF_GREEN["Confidence: GREEN\n(Direct site match)"]
        TIER1 -->|No| TIER2{"2. Autocomplete\nHint Match?"}
        TIER2 -->|Yes| CONF_GREEN
        TIER2 -->|No| TIER3{"3. Exact Normalized\nQuestion Match?"}
        TIER3 -->|Yes| CONF_GREEN
        TIER3 -->|No| TIER4{"4. Fuzzy Token Match?\n(Plurals, US, LinkedIn, Phone)"}
        TIER4 -->|Yes| CHECK_LEN{"Answer > 280 chars\nor Choice mapping?"}
        TIER4 -->|No| UNKNOWN["No Match\n(Leave field blank)"]

        CHECK_LEN -->|Long free-text| DRAFT_YELLOW["Confidence: YELLOW\n(Draft / Check manually)"]
        CHECK_LEN -->|Standard| CONF_GREEN
    end

    subgraph Action["3. DOM Application & User Control"]
        CONF_GREEN --> FILL_GREEN["Fill Value + Green Outline\n(Confident)"]
        DRAFT_YELLOW --> FILL_YELLOW["Fill Draft + Yellow Outline\n(Review required)"]
        UNKNOWN --> NO_FILL["Unfilled Input\n(User types by hand)"]

        FILL_GREEN & FILL_YELLOW & NO_FILL --> MANUAL_SUBMIT["User Reviews Form\n(Extension NEVER submits automatically)"]
    end
```

Each answer is keyed by the normalized question. Wording variants accumulate on the answer, and
stable ATS field names (e.g. `first_name`) are remembered per site. Matching tries these in order:
1. the same field on the same site;
2. the `autocomplete` meaning (given-name, email, tel…);
3. the same question;
4. a fuzzy token match that folds required markers, plurals, "LinkedIn URL"/"LinkedIn profile",
   "the US"/"United States" and "mobile"/"phone".

Several saved answers can claim one field: its id on this site, its exact wording, its declared
meaning, the intent it reads as, or (for name, email, phone, city, state, country, postal code,
LinkedIn, GitHub and website) the contact basic it asks for, however it was saved. Among those
direct claims **the latest answer wins**, then the more used: how often an old answer was
confirmed never outweighs a correction. A fuzzy resemblance only fills when no direct claim does.
A field id that pages generate (`:r3:`, `react-select-3-input`, `mui-12`, `input-4`, `answer`,
`textInput`…) is never remembered as the field's identity, and one id belongs to one question: a
newer answer captured under it takes it from the old one.

A site can reword a question and keep its id, or give its id to a different question; when the
field's id and its exact wording name two different saved answers, Fill compares the two wordings
by meaning (below; the question wordings only, never an answer). When they read as the same
question (`likely`), the id's newer answer fills, green. Anything less, or no reading at all, leaves
the exact wording's answer yellow, saying why: a similarity score never says two questions differ,
so there is no "different" verdict. An alternative whose own answer has
gone stale is never offered, and a legal or sensitive question (work authorization, sponsorship,
agreements, attestations, self-identification) is never asked about: it stays yellow, for you to
read.

**By meaning.** Fill reads wordings by meaning with the Tessl embedding model in `vani answers
similar` (docs/SIMILARITY.md), on this Mac, nothing sent anywhere. It does three things, each
only annotating: a confident fill still needs the words to match.
1. **A reworded id** (above): the two wordings, `likely` or nothing.
2. **A question Fill does not know:** its label against your saved questions' wordings. When
   exactly one saved answer reads as the same question (`likely`: cosine 0.95 or more, and no
   one-word contrast such as first/last or current/previous), it fills **yellow**, saying which
   saved question it matched. Two answers that both read alike fill nothing. On a real bank of 205
   answers this matched 1 of a SpaceX form's new questions ("Degree" ~ "degree type"); it is meant to
   be rare.
3. **A saved choice none of the options says:** your saved value against the field's options, in a
   request that is never cached on disk. The closest option is picked, **yellow**, only when it
   scores 0.85 or more and leads the next one by 0.05 (a blank placeholder option is not one). It is
   asked only when the words alone map to no option. On the 28 synthetic cases a field could reach
   (extension/test/vectors/option-picks.json, the model's own cosines; nothing held out: the cutoffs
   were read off these cases), words alone pick 8 right; this adds 8 more ("Hybrid" as "Mix of remote
   and office", "Twitter" as "X/Twitter", "Senior" as "Senior level"), picks none wrong, and leaves 12
   alone. This works in a native `<select>` and in a custom dropdown while Fill has its list open;
   in a type-to-search box (with typing allowed) the site's own search for your saved value goes
   first, and the embedding reads only what is listed after it.

Nothing that is legal, sponsorship, clearance, export control, self-identification, a contact basic,
an essay, a file or a password is read by meaning, on either side: the gate is fieldtriage's own
guard words (work authorization, visas such as H-1B and OPT/CPT, self-identification, consent; a
test fails when the extension's copy drifts from Go's) plus screening history, clearances, export
rules and age, and an answer marked for review,
secret or with several values is never offered. Bounds: 80 page labels and 600 texts per request,
8 option requests per Fill, 10 s for the whole phase (8 s per option while a list is open). A
`vani` built without Tessl, no model snapshot, an older Mac app or a timeout changes nothing, and
the Fill message says the check did not run (or, when it stopped partway, what it did before it
stopped); after the phase runs out of time, no option is asked about while Fill opens lists. A by-meaning fill saved as it was filled changes nothing
in your bank: it adds no wording, and your saved answer is not marked for review (an ordinary yellow
fill saved unchanged is), so the field is read by meaning again next time. Edit it, and your edit is
saved like any answer you type.

A choice is written confidently (green) only as the option with exactly its text, the one option it
matches once punctuation is set aside, or one with the same words once spellings are folded ("United
States" and "United States of America"); where that would be several ("C", "C++", "C#"), nothing is
chosen. Any other option it picks (a self-identification sentence, a place that begins with your
saved one, an option sharing most of its words) is yellow, and never one that says the opposite.

A question left empty says why in the panel when there is a reason: your saved start date has
passed, or your saved answer is not one of this form's options. A handle is not a URL: "GitHub
handle" and "GitHub username" are their own questions, while "LinkedIn", "LinkedIn URL" and
"LinkedIn profile" stay one.

When Vani filled a field and you submit it untouched, that is Vani's own fill coming back, not
your answer: it does not count as another use, add a wording or id, or turn a yellow fill green.
Edit it, however slightly, and it is saved as yours.

A value the page filled in itself (Workday's resume parser, an account's saved profile) that you
move on with, by Save and Continue, Next or Submit, is saved for review (yellow) when nothing you
saved answers that question yet. It never changes an answer you gave, never takes the site's field
id, and is never read from a self-identification or secret field, a checkbox or a radio. A page
script can set such a value, which is why it stays yellow until you edit or confirm it.

A question that names another country ("authorized to work in the UK") or asks the opposite way
round ("can you work without sponsorship?") reads as no intent, so it is neither filled from nor
saved over your general answer.

Choices map across option wordings ("No" → "No, I will not"). Degrees and fields of study map
across each site's names for them (`extension/src/optionfamilies.ts`): "MS", "Master's" and "Master
of Science" take "Master's Degree"; "ECE", "EE" and "Electronics and Communication Engineering" take
"Electrical Engineering"; "BME" takes "Biomedical Engineering", or "Engineering" when the list has
nothing narrower. Those picks are yellow, a tie between two options picks neither, and on a Workday
search list Vani searches again with the family's words when your own wording finds nothing. A choice with no matching option is
left alone, and an older answer to the same question is never used instead. Free-text answers over 280 characters are filled only as drafts, because they're usually
job-specific.

## Privacy and security (impact statement)

```mermaid
flowchart LR
    subgraph BrowserEnvironment["Browser Profile (Chrome / Safari)"]
        PAGE["Job Board Web Page\n(Greenhouse, Lever, etc.)"]
        CS["Content Script\n(Read-only form extraction)"]
        POPUP["Extension Popup / Panel\n(User View/Edit/Export)"]
        BG["Background Service Worker\n(Encryption & Sync Engine)"]
        LOCAL_STORE[("chrome.storage.local\n(Browser-only installs)")]
    end

    subgraph NativeMac["Native macOS Layer"]
        PIPE["Native Messaging Pipe\n(dev.vbcr.vani_apply / stdio)"]
        HOST["Vani Apply Native Host / Appex\n(Chunked streaming, strict origin)"]
        SAN["Security & Secret Sanitizer\n(Zero network egress, mode 0600)"]
        APPGROUP[("App Group: bank.json\n(Shared across browsers)")]
        LOG[("activity.jsonl\n(Event types & counts only)")]
    end

    PAGE <-->|Extract & Fill| CS
    CS <-->|Internal messaging| BG
    POPUP <-->|Direct UI actions| BG

    BG -->|If Mac App Connected| PIPE
    BG -->|If the Mac app has never answered| LOCAL_STORE

    PIPE --> HOST --> SAN
    SAN --> APPGROUP
    SAN --> LOG
```

- **Storage:** when the Vani Apply Mac app is installed and connected (native messaging host
  `dev.vbcr.vani_apply`), it holds the answers in one local file shared by Chrome and Safari. The
  popup says "Stored by the Vani Apply Mac app". Otherwise answers stay in `chrome.storage.local`
  in this browser profile ("Stored in this browser only"). The first time the app answers, any
  answers still in the browser are merged into the app's bank (the newer answer per question
  wins) and then removed from the browser; if that fails or the browser copy is unreadable it is
  left in place. If the app answers with an error, the extension reports it rather than
  silently writing to the browser, which would split the bank. From the first time the app
  answers, the bank is the app's for good: an app that then does not answer (not running, timed
  out) is an error too. Nothing is read from or saved to the browser in its place, Fill stops
  with "Vani could not read your saved answers", and captures and fill reports for the page are
  skipped, since the per-site off switch lives in the bank that could not be read. Large banks are streamed
  in 500 KB chunks so Chrome's 1 MB native-messaging reply limit is never exceeded.
  Nothing is sent over the network: the extension has no host permission for any server
  and makes no network requests. The only new channel is the local native-messaging pipe to the
  Mac app, whose activity log receives event names, the page hostname and counts, never answers
  or labels. Disk protection is the OS's (FileVault). Other extensions cannot read this storage.
- **Fill reports (since 2026-12-03):** after a Fill, a page step, Submit, Review, Apply, a correction,
  an undo or a save that stored answers, the page sends a report of the fields it could not finish to the Mac app, which appends
  it to `fill-reports.jsonl` (mode 0600, 2 MiB, one older generation kept as `fill-reports.1.jsonl`)
  in the same App Group folder. A report holds the page's own text for each such field (its question
  label, name, automation id and autocomplete token), its kind and widget, why it was left, the
  match route and a score band, timings (for the saved-answers read, also the time inside the Mac app and the number of chunks) and call
  counts, and a scan summary. A save's report holds one "learned" row per answer it stored (label, name,
  kind, never the answer), so `vani autofill issues` can mark an earlier miss "answered since". It never holds a value:
  not your answer, not the page's value, not the saved answer that failed to match, and not Review's
  reasons. A self-ID or secret field's label is withheld (only its class is kept). Labels are scrubbed
  of your contact details (the bank's contact answers and any contact fetched during that fill),
  emails and runs of 7 or more digits, then clipped to 200 characters. That scrub is best-effort: a
  page that prints something personal in a label in another form could still leave it in the file.
  The browser's sender supplies the hostnames, never the page. If the Mac app is missing or too old
  to take a report, the report is dropped and only a count is carried; nothing is queued in the
  browser. A host you disabled sends nothing. `vani autofill issues` reads the file; delete the two
  files to clear it.
- **Native port (Chrome):** bank ops share one `connectNative` port (`src/nativeport.ts`) instead of
  launching the host per message. The host is one serial loop, so replies arrive in request order
  and are matched by position (no request ids; the protocol is unchanged). Up to 4 calls are in
  flight and 64 pending in all; a call that times out (5 s) or a lost connection closes the port and
  rejects everything pending, since a late reply would be matched to the wrong call, and the next
  call reconnects. Only read-only ops (`ping`, `get`, `getChunk`, `resumeGet`, `resumeInfo`, `resumeRecent`) are
  retried once, and only after a disconnect. Ops that can take seconds
  (`draft`, `jobFind`, `jobMark`, `jobsIngest`) and any unknown op still use one process per message,
  as do all calls while the port is backing off after failed connections (1 s doubling to 30 s).
  Safari, and a Chrome without `connectNative`, keep the per-message path.
- **Never stored or filled:** password fields; card, CVV and expiry fields; SSN, tax-id, passport and
  driver's-licence fields; bank, routing and IBAN fields; date of birth; security questions; one-time
  codes; captchas. Recognition uses input type, `autocomplete` and label words. An import cannot
  bring them in either: they are dropped and counted.
- **Review sends saved answers, minus personal ones:** **Review** is the one feature that sends your saved
  answers (and the page's current values) off this browser: through the Vani Apply agent and `vani autofill`
  to the provider you chose (see "Review with Claude Code, Antigravity or Manvi"). Secret fields and answers
  never go, and self-identification only when that setting is on. Personal data (name, contact details,
  work authorization) is checked out by shape and by your saved values: such an answer goes as its key and
  wordings with no value, such a field without its value, and a question, wording, key or posting line that
  holds your saved name or a contact detail is left out (vani applies the same check again). The checks are
  patterns and word matches, with gaps listed in docs/RUNTIME.md ("Reviewing a filled form"). It runs only
  when you press Review.
- **Opt-in:** voluntary self-identification (gender, race/ethnicity, veteran, disability,
  orientation) is saved and filled only if you turn it on in the popup. It's shown masked in the
  list.
- **Never touched:** file uploads other than the job's resume and cover letter (the Workday Resume/CV box is covered above), and the Submit button.
- **Permissions:** `storage`, `activeTab`, `scripting` (to run on a non-ATS page when you ask) and
  `nativeMessaging` (to talk to the Vani Apply Mac app only), plus content-script access to the ATS
  hosts above. Only the background script and popup call the native host, never page content
  scripts.

### Chrome Web Store permissions & privacy justifications

The Chrome Web Store target (`bun run build.ts --store` → `dist-chrome-store/` and `dist-chrome-store.zip`)
is an **autofill-only** bundle: it omits the static developer `key`, omits `unlimitedStorage`, and strips
job-board scraping and multi-page crawling modules (`src/scraper.ts`, `src/crawler.ts`, `src/crawlrun.ts`,
`src/linkedin.ts`) at build time. Every declared permission, host pattern, and frame flag in
`dist-chrome-store/manifest.json` serves form autofill:

- **Permissions (4 total; `unlimitedStorage` is omitted from the store build):**
  - `storage`: Stores the user's saved answer bank and extension preferences in `chrome.storage.local`
    (capped at 10 MB via `MAX_LOCAL_BANK_BYTES` when the Mac app is not connected) and tracks active
    form frames across service-worker restarts in `chrome.storage.session`.
  - `activeTab`: Lets the user trigger Fill, Save, or Re-scan from the popup or keyboard shortcut on a
    company career page whose custom domain is not in the 18 default ATS host patterns, only when the
    user explicitly invokes the extension on that tab.
  - `scripting`: Injects `content.js` on demand when `content-boot.js` reports an owning ATS frame or
    when the user invokes the extension on a non-listed career page via `activeTab`.
  - `nativeMessaging`: Connects exclusively to the local `dev.vbcr.vani_apply` native host bundled with
    the Vani Apply Mac app so answers, resumes, and cover letters stay synced on-device without a cloud
    account. Only the background service worker and popup call the native host; page content scripts
    never do.
- **Host permissions (18 ATS patterns in `extension/static/manifest.json:L13-L32`):**
  Vani Apply only requests host access for hosted Applicant Tracking System (ATS) application domains so
  it can detect application forms, offer the in-page Fill panel, and capture edits automatically:
  - **Greenhouse (4):** `https://boards.greenhouse.io/*`, `https://job-boards.greenhouse.io/*`,
    `https://boards.eu.greenhouse.io/*`, `https://job-boards.eu.greenhouse.io/*` (US and EU classic
    and next-gen Greenhouse boards).
  - **Lever (2):** `https://jobs.lever.co/*`, `https://jobs.eu.lever.co/*` (US and EU Lever application
    forms).
  - **Ashby (1):** `https://jobs.ashbyhq.com/*` (Ashby hosted application forms).
  - **Workday (2):** `https://*.myworkdayjobs.com/*`, `https://*.myworkdaysite.com/*` (company-tenant
    and shared Workday multi-step application portals).
  - **SmartRecruiters (1):** `https://jobs.smartrecruiters.com/*` (SmartRecruiters application pages).
  - **Workable (1):** `https://apply.workable.com/*` (Workable application forms).
  - **iCIMS (1):** `https://*.icims.com/*` (tenant-hosted iCIMS portals and embedded application iframes).
  - **BambooHR (1):** `https://*.bamboohr.com/*` (company BambooHR career application pages).
  - **Jobvite (1):** `https://jobs.jobvite.com/*` (Jobvite application forms).
  - **SAP SuccessFactors (4):** `https://*.successfactors.com/*`, `https://*.successfactors.eu/*`,
    `https://*.sapsf.com/*`, `https://*.sapsf.eu/*` (US and EU SAP SuccessFactors career portals and
    embedded frames).
- **Content script `all_frames: true` (`extension/static/manifest.json:L49-L74`):**
  Many companies embed Greenhouse, Lever, iCIMS, or SAP SuccessFactors application forms inside
  cross-origin `<iframe>` elements on their own careers sites. Running the tiny `content-boot.js`
  bootstrap with `all_frames: true` allows Vani Apply to detect and fill those embedded ATS forms.
  In `extension/src/content-boot.ts:L21-L35`, `coveredByParent(win)` checks whether the frame is a
  same-origin child frame and `bootContent()` exits immediately without requesting `content.js`—only
  top-level or cross-origin owning frames ask the background worker to inject the full content bundle.

## Limits

- **Widgets & multi-select:** Native inputs, ARIA combobox/listbox/radio/checkbox/switch, button dropdowns (`aria-haspopup=listbox`), and `contenteditable` editors are read and filled by opening the widget, clicking the matching option, and verifying the widget shows it (unconfirmed fills report `"manual"`). Multi-select (`<select multiple>`, `aria-multiselectable`, react-select/MUI chip pickers) adds saved chips without clearing existing selections except under "overwrite typed values" on `<select multiple>`; unrecognised chip inputs stay `"manual"`.
- **Search-as-you-type & dates:** Autocomplete fields (except Workday prompts, above) are typed only when "type into search fields" is enabled in the popup (one query, cleared if nothing matches; otherwise `"manual"`). A typed search is waited for until its list settles: an option that is the saved text is taken as soon as it shows, one that only resembles it once the list has stood still for 300 ms, for at most 2.5 s and within the Fill's drive budget (`PROMPT_FILL_CAP_MS`) and deadline. When the typed text hides a complete list, it is cleared so the on-device picker reads the whole list. A saved bare city is widened by your saved state (or a saved "City, State, Country" location) to pick among "City, State, Country" options, yellow. A combobox left as it was says why in the fill report (`list_empty`, `no_option_matched`, `kept_not`, `fill_error`) with the options it saw; the one exception is a where-you-live field (City, Location, Current location) with "Type my city into location search boxes" on (the default), typed with the saved city only and filled yellow. `<input type=date|month>` set ISO strings via the native setter + input/change events (never guessing a missing day); `type=week`, read-only pickers, and `aria-haspopup=dialog|grid` stay `"manual"`.
- **Workday prompts (search-and-pick):** A Workday field that is an `input[data-uxi-widget-type=selectinput]` inside a `[data-uxi-widget-type=multiselect]` container is the `combobox` widget (kind `select`; no new widget name, the fill-report contract is unchanged). Its value is the chip labels of its own `selectedItemList`, never the text in the search box, so text left in the box is no value and a required prompt holding only text is `empty_required` at the step. Its popup (`responsiveMonikerPrompt`, tied back by `data-associated-widget` to the container id, appended near the end of `<body>`) is never scanned as fields. Fill types the saved value (native value setter, `input`, then Enter keydown/keypress/keyup), waits up to 3 s for this field's popup to show search results (`issearch="true"`), picks among the `promptLeafNode` options only with the usual option matching (an exact label is green, a near one yellow), clicks it with mousedown/mouseup/click, and counts the field filled only when this field's own chip list, read again after the search text is cleared and the popup closed, shows the chip it added (waited for up to 2 s). Every way out of a value re-reads the chips against those before it: a pick that took anyway (Enter chose a sole match, the chip reads differently from its option, the chip came late) is a fill, recorded for undo, green only when the chip reads as the saved value (case and spacing only: "C#" is not "C++"), else yellow. It never clicks an option that is not positively "Not Checked" (clicking a checked option of a multi-select removes it) and never a category (a menu item with no leaf, or a leaf with a side charm); a popup that never opens, has no results, offers only categories, or a chip that never appears is `"manual"` with the search text cleared and the popup closed by a click outside it (Escape does not close it): on the page's job heading (`jobTitleHeading`), else the first visible h1 to h3 that is outside the popup and in no control or link, else the body; a popup still open afterwards is said so in the field's note, and the chips still decide the outcome. Prompts are driven one at a time, and each value of a multi-select is searched in its own round. The field is read again when its turn comes and before each click, not as it was scanned: a single-select (the popup said so, or exactly one chip changed since the scan) that holds a chip is `has_value` and never clicked (except an "overwrite" Fill replacing the very chips it scanned), and a value already held, by its own words or as the option the matcher would pick for it, is skipped. Time is bounded: no step starts past the field's budget (10 s), a whole Fill spends at most 12 s on prompts (`PROMPT_FILL_CAP_MS`, so a tab-wide Fill answers within the 20 s frame reply limit), a field that leaves the page stops the drive, and prompt time is left out of the rounds' 6 s budget as the meaning wait is. Only the prompt driver writes to a prompt: one is never a split phone's code control. The person's focus goes back to where it was. A closed prompt does not say whether it is single or multi: the popup's `data-uxi-prompt-type` does, and Fill remembers it for the page. Until then a prompt with no chip is treated as multi (every saved value is offered, and Fill stops after one once the popup says single), one chip is single (a field that already holds a chip is `has_value`, even a Skills field with one skill: Fill never guesses to add to it), and more than one chip is multi (Fill adds the values it lacks and never clicks a chip that is already there). Undo deletes (`DELETE_charm`) only the chips Fill recorded as confirmed added, and only if still present: a chip that was there before, or that the person added meanwhile, is never touched (the field then reads as changed, so undo reports it by hand). Review's lazy option peek skips prompts. Observed on a live Safari page (2026-12-03); a single-select pick, a hierarchical list and Chrome are not yet seen live.
- **Workday repeatable sections (Add):** Workday's Work Experience, Education, Languages, Certifications and Websites open with no entry, so a saved entry has nowhere to go until Add is pressed. On a Fill you started (the panel's Fill, the shortcut, the toolbar button, the popup's Fill; never the step audit or any background path) on a Workday host (`myworkdayjobs.com`, `myworkdaysite.com`, `workday.com` and their subdomains, matched on label boundaries: no button is pressed, added or deleted, on any other host, whatever its markup), `src/entries.ts` finds each section by Workday's own markup (a `[role=group]` whose `aria-labelledby` ends `-section` and holds `button[data-automation-id=add-button]`; its entries are the `[role=group]` groups whose `aria-labelledby` ends `-<n>-panel`; an entry's Delete is the button of its heading row whose text is "Delete", the only button ever pressed to remove one). A generic "Add another" on any other page is never pressed. The phase runs before the scan, so a new entry's fields are ordinary round-1 fields and are filled in the same Fill. Every section with no entry gets one probe press of Add first (before any section is topped up, so the second pass sees which questions the sections share): the new entry stays when some field of it reads a saved answer, and is deleted again when none does (the status says "no saved entries"; the same page and saved answers are not probed again for the life of the page, and the status says so). Entries already on the page, yours or an earlier Fill's, are counted and never removed or changed (Overwrite included), so a second Fill adds nothing twice. Entry n is read by relabelling entry 1's fields as entry n (`sections.entryAs`: "Job title (vani section n)", the label the scan gives that field in the n-th entry, so an answer saved under another wording of the question counts too; the direct matcher, not the meaning check, so a field only the meaning check would match counts as no answer). A field inside an entry is numbered by its entry's position among its section's entries in document order (`extract.numberRefs`, `wdsections.panelOf`), found from the field up so a scan of one entry numbers it as a scan of the page does; the number in the panel's id is the page's own counter and is not read, and a field that is hidden while another is on ("To" under "I currently work here"), another entry's Delete or the counter do not move the numbers. A field outside every entry is counted over the page, apart from these. A label that appears more than once in one entry takes its occurrence ("Description 2": the first is "Description") and none of them decides whether an entry has an answer. An entry counts only when a field that only this section asks (no field of the same kind and label in another section) reads a saved answer as entry n, or, when the section has no such field, two fields do, and the count ends at the first entry with no answer (a stale "... vani section 7" does not add seven entries). An untouched entry is still untouched after a Delete renumbers it: the comparison ignores the entry mark. Work-history dates ("From", "To", "Start date", "End date") are history, not today's date: a saved past one fills (`test/workdaydates.test.ts`). Bounds: 10 entries per section, 20 presses per Fill, each press waits 3 s for its entry and fields. One deadline, started when the Fill starts (`fill.ts FILL_SOFT_MS`, 12 s), cuts every slow phase: no entry press, prompt step or new round starts past it (the entries phase also keeps to its 6 s share of the prompts' 12 s budget), and the sweep of untouched entries starts no Delete past `FILL_HARD_MS` (15 s); with one overshoot wait of a phase on top (a Delete's 1.5 s, a prompt's 1 s close) a tab-wide Fill replies well inside the 20 s limit (`frames.ts FRAME_REPLY_MS`; `test/workdayentries.test.ts` derives it from these constants). The meaning wait and the contact asks have their own limits and are not covered by it. When the deadline or a limit cuts work, the status says to press Fill again, and the second Fill continues (an entry left untouched by the cut stays Fill's and is counted, not added twice). An entry Fill made is tracked by its section id and its own panel id (`<Section>-<n>-panel`), never by element, so a section the page re-renders on Add is found again; a press that shows more than one new entry claims all of them. An entry is untouched while every field reads as it did right after the page rendered it (a lone checkbox reads "no", a select its default); an untouched one is deleted when Fill wrote nothing into it (the sweep, last entry of a section first), a failed Delete stays tracked and is tried again, and an entry that cannot be read, or has no longer the fields it had, is kept. A file attached to the entry (the input's files, or an uploaded-file item shown in it; the item selector is the one `formaudit.ts` reads, not yet seen in a live entry) counts as content. One Undo puts back the fields Fill wrote and then deletes the entries Fill made that are still on the page, unless a field of one was changed since Fill wrote it or differs from what the entry held when it was made and Fill did not write it (kept, and said). Whether Workday renumbers the panels' ids after a Delete is unverified; the numbering above does not depend on it. A Workday prompt left undone reports why in the fill report's `detail` (`no_option_matched`, `only_categories`, `prompt_slow`, `prompt_stuck`, `prompt_gone`; `fill.ts PROMPT_CODE`, `test/vectors/fill-report.json`): an installed Vani Apply that predates these names refuses such a report, so update the app with the extension. Tests: `test/workdayentries.test.ts` (fake DOM), `test/workdaysections.test.ts` (numbering, year-only dates) and `test/workdayentries.html` (headless Chrome, with the real content script, through `test/live.ts`; `?owner` is the shape a live NVIDIA My Experience step was read to have: four Work Experience entries whose "I currently work here" boxes share one name, Month and Year spinbuttons under a legend, year-only Education dates).
- **Shadow roots & frames:** Scans enter open shadow roots and same-origin iframes (cross-origin unlisted embeds only when the popup grants `activeTab`). Each frame's content script registers in `chrome.storage.session`; frame scans time out after 20 s. Per-page scans cap at 500 fields / 40,000 nodes.
- **Character limits (`maxlength`):** Before writing `.value`, Fill checks live UTF-16 length (newline = 1 in `<textarea>`, 0 in single-line inputs) and refuses over-limit answers (`too_long`, yellow outline) rather than silently truncating; pre-submit audit flags any over-limit values already on the form. Server-side limits and cleared search queries are not covered.
- **Repeated sections & compound fields:** Entry 2+ of repeating sections saves/fills as `<question> (vani section n)` while still reading legacy `<question> section n` keys. Split dates (month/day/year) and split phones (country code + number) map to one saved answer each. A date whose only control is a year (Workday's Education "From" and "To (Actual or Expected)": a `fieldset` with a legend holding one Year spinbutton, no other date part) is one date too, saved and filled as "YYYY"; any saved shape fills it with its year (a month input is never given "YYYY-"). Inside a Workday entry a split date is labelled with its section and legend ("Work Experience From", "Education To (Actual or Expected)": a bare "From" or "Year" is asked by more than one section), numbered by entry like any other field; other labels there are unchanged. The section name is cut at 40 characters, so a long heading cannot make From and To one key; a date's per-site identity is its own control's automation id (`formField-firstYearAttended`), not its parts'. Year-only dates and that identity are Workday-shaped only (its `dateSection*-input` parts, or a control inside an entry panel); another site's lone year box stays a text field, and its split date keeps the nearest automation id. Old saved "from"/"to" Workday date keys are not read for "<Section> From/To": those dates are saved again under the new labels. A non-date label that two Workday sections share ("Location", "Description") shares one key per entry number. A date field takes only a saved answer that reads as a date, and never one worded for the other end of the period ("to" is a stopword, so "Work Experience To" and "work experience from" would otherwise match). A fill report detail a reader does not know costs that row its detail, not the row or the report. The checkboxes of one name in different entries ("I currently work here" is `currentlyWorkHere` in every Work Experience entry) are one field each, labelled by their own label, not one group. A name that falls back to a Workday id drops its instance counter ("education-17--fieldOfStudy" is "education--fieldOfStudy"). Entry n of a question whose entry 1 is held under another wording ("Degree" held by "degree type") is held by that wording's entry n ("degree type vani section 2"), in the extension (`bank.ownerIndex`) and the Mac app (`Editing.owner`).
- **Auto-capture & exclusions:** Answers commit on submit/Next/Enter/route-change/`pagehide`/`visibilitychange` once a page shows `>= 3` questions (smaller pages require **Save answers**; identical values are deduplicated). Search controls (`type=search`, `role=search`, `<search>`) and hidden non-tabbable React-Select helpers (`aria-hidden=true` + negative `tabindex`) are skipped. Why-this-company prompts never autofill from saved answers (Draft/Suggest only, though panel history buttons can still paste an earlier answer manually). Country dropdowns ignore trailing dial codes (`United States +1`) unless the question asks specifically for a dialing/country code, and verify flag icons when only `+1` remains visible.
- **Performance & labels:** Question matching uses bounded 8,192-entry caches. Labels derive from ARIA, `<label>`, legends, and containers (falling back to field `name`). Workday button dropdowns, Workday date parts, and `pagehide` content-script delivery rely on fixture coverage (`test/dom.html`), not live site scraping. Not coupled to digest application packets.

## Develop

```bash
bun test --cwd /Users/bharath/Code/apps/Vani/extension         # unit, store, and shared vector suites
bun run /Users/bharath/Code/apps/Vani/extension/build.ts       # builds dist-chrome/, dist-safari/, dist-test/
bun run /Users/bharath/Code/apps/Vani/extension/build.ts --store # builds autofill-only dist-chrome-store/ & dist-chrome-store.zip
bun run /Users/bharath/Code/apps/Vani/extension/test/serve.ts  # local fixture harness at http://127.0.0.1:4789/test/dom.html
bun run /Users/bharath/Code/apps/Vani/extension/test/live.ts   # headless Chrome integration suite (isolated profile)
```

`test/live.ts` drives headless Chrome over the DevTools pipe (no `key` or `nativeMessaging`, using `http://127.0.0.1` permission in place of `activeTab`) to verify cross-origin iframe aggregation, frame survival across worker restarts, `test/dom.html`, and real open-shadow-root timing (`< 150 ms` after options render).

`bun test` covers `test/bankindex.test.ts` (2,000-answer parity), `test/fillwait.test.ts` (MutationObserver waits/teardown across up to 64 shadow roots), `test/bankcache.test.ts` (memo invalidation), `test/rounds.test.ts` (3-round / 6 s cascading dropdown waits), `test/concept.test.ts`, and shared fixtures `test/vectors/classify.json` and `test/vectors/concept.json` (shared with Mac Swift tests—do not edit by hand).

### Type-check gate

`bun test` does not type-check. From `extension/`, run:

```bash
sh scripts/typecheck.sh        # or: bun run typecheck
```

`scripts/typecheck.sh` verifies `bun install --frozen-lockfile`, checks the pinned `tsc --version` from `package.json`, and runs `./node_modules/.bin/tsc -p tsconfig.json --noEmit` against `src/`.

### Native Messaging & Reliability Hardening

- **Single-port native caching:** Caches one native port per runtime and picks up `chrome.runtime.connectNative` after initial import.
- **Probe timeout isolation:** Splices expired frame probe timeouts cleanly so stale probes do not break active channels.
- **Bank cache generation invalidation:** `fresh()` bumps generation counters and discards stale in-flight fetches.
- **Manifest V3 CSP compliance:** Answer import file pickers attach via script listeners (no inline `onclick`).
