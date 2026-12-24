import Foundation

/// Every surface, control, action and anchor of the app a demo can drive. `cmd/vani-demo/catalog.json` is the
/// canonical copy, embedded by the Go tool; `DemoCatalogTests` fails when the two differ. An id here is not a
/// promise that it is wired: `DemoWiringTests` lists what is still pending, and the live `catalog` op says
/// what is mounted.
public struct DemoCatalog: Codable, Equatable, Sendable {
    public struct Surface: Codable, Equatable, Sendable {
        public enum Kind: String, Codable, Sendable { case pane, view, sheet, popover, window, section }
        public let id, title, group: String
        public let kind: Kind
        /// Opt-in, off by default or experimental in the code today.
        public let labs: Bool
        public let summary: String
        /// Opened first by `show`.
        public let parent: String?
    }

    public struct Control: Codable, Equatable, Sendable {
        public enum Kind: String, Codable, Sendable { case choice, toggle, text, number }
        public let id, surface: String
        public let type: Kind
        /// Nil for a choice whose options depend on the data; those are checked while the control is mounted.
        public let values: [String]?
        public let labs: Bool
    }

    public struct Action: Codable, Equatable, Sendable {
        public let id, surface, summary: String
        public let labs: Bool
    }

    public struct Anchor: Codable, Equatable, Sendable {
        /// A region is an anchor `scroll` can also move.
        public enum Kind: String, Codable, Sendable { case anchor, region }
        public let id, surface: String
        public let kind: Kind
    }

    public let version: Int
    public let surfaces: [Surface]
    public let controls: [Control]
    public let actions: [Action]
    public let anchors: [Anchor]

    public func surface(_ id: String) -> Surface? { surfaces.first { $0.id == id } }
    public func control(_ id: String) -> Control? { controls.first { $0.id == id } }
    public func action(_ id: String) -> Action? { actions.first { $0.id == id } }
    public func anchor(_ id: String) -> Anchor? { anchors.first { $0.id == id } }

    /// The surface and its parents, outermost first. Bounded by the catalog's size, so a cycle cannot hang it.
    public func path(to id: String) -> [Surface] {
        var out: [Surface] = [], next: String? = id
        while let n = next, let s = surface(n), !out.contains(s) { out.insert(s, at: 0); next = s.parent }
        return out
    }

    public static let current = DemoCatalog(version: 1, surfaces: surfaceList, controls: controlList,
                                            actions: actionList, anchors: anchorList)

    private static func s(_ id: String, _ title: String, _ group: String, _ kind: Surface.Kind, _ summary: String,
                          _ parent: String? = nil, labs: Bool = false) -> Surface {
        Surface(id: id, title: title, group: group, kind: kind, labs: labs, summary: summary, parent: parent)
    }

    private static func c(_ id: String, _ surface: String, _ type: Control.Kind, _ values: [String]? = nil,
                          labs: Bool = false) -> Control {
        Control(id: id, surface: surface, type: type, values: values, labs: labs)
    }

    private static func a(_ id: String, _ surface: String, _ summary: String, labs: Bool = false) -> Action {
        Action(id: id, surface: surface, summary: summary, labs: labs)
    }

    private static func n(_ id: String, _ surface: String, _ kind: Anchor.Kind = .anchor) -> Anchor {
        Anchor(id: id, surface: surface, kind: kind)
    }

    private static let surfaceList: [Surface] = [
        s("home", "Home", "Home", .pane, "Overview: counts, top roles, pipeline health and recent activity"),
        s("jobs", "Jobs", "Jobs", .pane, "Ranked postings with filters, insights and a detail view"),
        s("audit", "Audit", "Audit", .pane, "Blind check of the engine's picks, one role at a time"),
        s("pipeline", "Pipeline", "Pipeline", .pane, "Health, last run, spend and ledger of the daily run"),
        s("answers", "Answers", "Answers", .pane, "Saved application answers that Fill reuses"),
        s("activity", "Activity", "Activity", .pane, "What Vani captured and filled, newest first"),
        s("browsers", "Browsers", "Browsers", .pane, "Safari and Chrome extension setup"),
        s("settings", "Settings", "Settings", .pane, "Models, exclusions, notes, data and privacy"),
        s("home.top_roles", "Top roles", "Home", .section, "The highest priority new roles", "home"),
        s("home.pipeline", "Pipeline card", "Home", .section, "Last run and next run at a glance", "home"),
        s("home.activity", "Activity card", "Home", .section, "The latest captures and fills", "home"),
        s("jobs.insights", "Insights", "Jobs", .view, "Charts over the listed postings", "jobs"),
        s("jobs.insights.scatter", "Relevance and age", "Jobs", .section, "Every listed role by relevance and age", "jobs.insights"),
        s("jobs.insights.fit", "Role fit", "Jobs", .section, "Listed roles by fit", "jobs.insights"),
        s("jobs.insights.skills", "Skills to build", "Jobs", .section, "Skills the postings ask for that the resume lacks", "jobs.insights"),
        s("jobs.insights.age", "Age", "Jobs", .section, "Listed roles by posting age", "jobs.insights"),
        s("jobs.insights.keywords", "Top keywords", "Jobs", .section, "The keywords postings use most", "jobs.insights"),
        s("jobs.insights.companies", "Companies", "Jobs", .section, "Companies with the most listed roles", "jobs.insights"),
        s("jobs.insights.pay", "Pay", "Jobs", .section, "Stated pay ranges", "jobs.insights"),
        s("jobs.insights.places", "Where", "Jobs", .section, "Listed roles by place", "jobs.insights"),
        s("jobs.searches", "Saved searches", "Jobs", .view, "Search links to open by hand on job boards", "jobs"),
        s("jobs.location", "Location filter", "Jobs", .popover, "Countries, states and areas, with remote options", "jobs"),
        s("jobs.selection", "Several roles selected", "Jobs", .view, "Summary and actions for a selection of roles", "jobs"),
        s("jobs.detail", "Posting", "Jobs", .view, "One posting: fit, reasons, resume, facts, note and description", "jobs"),
        s("jobs.detail.apply", "Apply kit", "Jobs", .section, "Answers and files ready for the application", "jobs.detail"),
        s("jobs.detail.resume", "Tailored resume", "Jobs", .section, "Build, check and use a resume for this role", "jobs.detail"),
        s("jobs.detail.reasons", "Why this role", "Jobs", .section, "Reasons and gaps from the reading", "jobs.detail"),
        s("jobs.detail.retriage", "Re-triage", "Jobs", .section, "Ask the triage model to read this role again", "jobs.detail"),
        s("jobs.detail.ranking", "Ranking", "Jobs", .section, "The factors behind the priority score", "jobs.detail"),
        s("jobs.detail.keywords", "Keywords", "Jobs", .section, "Resume keywords matched and missing", "jobs.detail"),
        s("jobs.detail.postings", "Other postings", "Jobs", .section, "Other roles at this company", "jobs.detail"),
        s("jobs.detail.facts", "Facts", "Jobs", .section, "Pay, place, level, sponsorship and dates", "jobs.detail"),
        s("jobs.detail.note", "Note", "Jobs", .section, "A private note on the role", "jobs.detail"),
        s("jobs.detail.description", "Description", "Jobs", .section, "The posting text", "jobs.detail"),
        s("jobs.retriage.confirm", "Confirm re-triage", "Jobs", .sheet, "Cost of reading one role again, before it is spent", "jobs.detail"),
        s("jobs.batch.confirm", "Confirm batch re-triage", "Jobs", .sheet, "Cost of reading the selected roles again, before it is spent", "jobs.selection"),
        s("jobs.triage.top", "Re-triage top roles", "Jobs", .sheet, "Choose how many of the top roles to read again", "jobs"),
        s("jobs.resume.confirm", "Confirm resume build", "Jobs", .sheet, "Cost of a tailored resume, before it is spent", "jobs.detail"),
        s("jobs.draft", "Draft an answer", "Jobs", .sheet, "Draft one application answer for this role", "jobs.detail"),
        s("jobs.resumes", "Saved resumes", "Jobs", .sheet, "Resume files saved for this role", "jobs.detail"),
        s("jobs.cover.delete", "Delete cover letter", "Jobs", .sheet, "Confirms deleting this role's cover letter", "jobs.detail"),
        s("studio", "Resume Studio", "Resume Studio", .window, "Edit, redraft, fit and compare a tailored resume", "jobs.detail"),
        s("studio.page", "Page", "Resume Studio", .view, "The rendered resume page", "studio"),
        s("studio.coverage", "Coverage", "Resume Studio", .view, "Posting keywords the resume covers and misses", "studio"),
        s("studio.versions", "Versions", "Resume Studio", .view, "Stored versions and what changed between them", "studio"),
        s("studio.redraft", "Redraft", "Resume Studio", .sheet, "Re-pick bullets with an instruction and locks", "studio"),
        s("studio.swap", "Swap a bullet", "Resume Studio", .popover, "Replace a bullet with another from the knowledge base", "studio"),
        s("audit.options", "Draw options", "Audit", .popover, "How many disagreement, neighbour and engineering picks to add", "audit"),
        s("pipeline.run", "Run now", "Pipeline", .sheet, "Choose boards and limits for a manual run", "pipeline"),
        s("pipeline.schedule", "Run on schedule", "Pipeline", .section, "Keep the daemon running for the daily run", "pipeline", labs: true),
        s("pipeline.last_run", "Last run", "Pipeline", .section, "Result, counts and progress of the last run", "pipeline"),
        s("pipeline.doctor", "Pipeline doctor", "Pipeline", .section, "A model review of failures, after its cost is confirmed", "pipeline"),
        s("pipeline.spend", "Spend today", "Pipeline", .section, "Calls and cost by backend", "pipeline"),
        s("pipeline.ledger", "Ledger", "Pipeline", .section, "Postings by status", "pipeline"),
        s("pipeline.config", "Configuration", "Pipeline", .section, "Boards and decision models in use", "pipeline"),
        s("pipeline.doctor.confirm", "Confirm doctor review", "Pipeline", .sheet, "Estimated cost and budget of a doctor review", "pipeline.doctor"),
        s("pipeline.doctor.report", "Doctor report", "Pipeline", .sheet, "Findings and suggested fixes", "pipeline.doctor"),
        s("answers.edit", "Edit answer", "Answers", .sheet, "Change one saved answer", "answers"),
        s("answers.add", "Add answer", "Answers", .sheet, "Write a new answer by hand", "answers"),
        s("answers.draft", "Draft an answer", "Answers", .sheet, "Draft an answer to a free text question", "answers"),
        s("answers.duplicates", "Review duplicates", "Answers", .sheet, "Merge answers to the same question", "answers"),
        s("answers.duplicates.merge", "Confirm merge", "Answers", .sheet, "Confirms merging the chosen duplicates", "answers.duplicates"),
        s("answers.delete", "Delete answers", "Answers", .sheet, "Confirms deleting the selected answers", "answers"),
        s("activity.clear", "Clear activity", "Activity", .sheet, "Confirms clearing the activity log", "activity"),
        s("browsers.safari", "Safari", "Browsers", .section, "Safari extension state", "browsers"),
        s("browsers.chrome", "Chrome", "Browsers", .section, "Chrome extension and connector", "browsers"),
        s("settings.self_id", "Self-identification", "Settings", .section, "Whether self-identification answers are saved", "settings", labs: true),
        s("settings.sites", "Sites kept off", "Settings", .section, "Sites where the extension stays off", "settings"),
        s("settings.vani", "Vani", "Settings", .section, "Config and state locations for Jobs and drafting", "settings"),
        s("settings.guided", "Guided setup", "Settings", .section, "Opens the setup wizard again", "settings"),
        s("settings.models", "Models", "Settings", .section, "Decision and language models, prices and workflows", "settings"),
        s("settings.motivation", "What you care about", "Settings", .section, "Notes used for why this company drafts", "settings"),
        s("settings.exclusions", "Exclude postings", "Settings", .section, "Titles, companies and places to drop", "settings"),
        s("settings.agent", "Browser suggestions", "Settings", .section, "The agent that answers Suggest", "settings"),
        s("settings.bank", "Bank", "Settings", .section, "Export, import and clear saved answers", "settings"),
        s("settings.support", "Support", "Settings", .section, "Guides and the diagnostic bundle", "settings"),
        s("settings.privacy", "Privacy", "Settings", .section, "What is stored and where", "settings"),
        s("settings.models.catalog", "Model catalog", "Settings", .sheet, "Search a provider's models and pick one", "settings.models"),
        s("settings.models.provider", "Provider", "Settings", .sheet, "Add or edit a model provider", "settings.models"),
        s("settings.bank.clear", "Clear bank", "Settings", .sheet, "Confirms clearing every saved answer", "settings.bank"),
        s("setup", "Guided setup", "Setup", .sheet, "Boards, target, models and a first fetch, in four steps", "home"),
        s("setup.watchlist", "Boards", "Setup", .view, "Choose company boards to watch", "setup"),
        s("setup.target", "Target", "Setup", .view, "Describe the roles to look for", "setup"),
        s("setup.models", "Models", "Setup", .view, "Check the model settings", "setup"),
        s("setup.verify", "Verify", "Setup", .view, "Fetch one board to check the setup", "setup"),
    ]

    private static let controlList: [Control] = [
        c("jobs.view", "jobs", .choice, ["new", "saved", "applied", "hidden", "all", "pending"]),
        c("jobs.sort", "jobs", .choice, ["default", "priority", "relevance", "fresh", "company", "salary"]),
        c("jobs.query", "jobs", .text),
        c("jobs.insights.shown", "jobs", .toggle),
        c("jobs.searches.shown", "jobs", .toggle),
        c("jobs.hide_duplicates", "jobs", .toggle),
        c("jobs.filter.categories", "jobs", .text),
        c("jobs.filter.fits", "jobs", .text),
        c("jobs.filter.work_modes", "jobs", .text),
        c("jobs.filter.sponsorships", "jobs", .text),
        c("jobs.filter.seniorities", "jobs", .text),
        c("jobs.filter.min_salary", "jobs", .number),
        c("jobs.filter.min_relevance", "jobs", .number),
        c("jobs.filter.max_age_days", "jobs", .number),
        c("jobs.filter.currency", "jobs", .choice, ["USD", "CAD", "EUR", "GBP", "AUD", "CHF", "SGD", "NZD", "INR", "JPY", "SEK", "NOK", "DKK", "PLN", "CNY", "TWD", "KRW", "MYR", "RON", "RSD", "SAR"]),
        c("jobs.filter.salary_listed", "jobs", .toggle),
        c("jobs.filter.open_only", "jobs", .toggle),
        c("jobs.filter.countries", "jobs.location", .text),
        c("jobs.filter.states", "jobs.location", .text),
        c("jobs.filter.areas", "jobs.location", .text),
        c("jobs.filter.remote_only", "jobs.location", .toggle),
        c("jobs.filter.or_remote", "jobs.location", .toggle),
        c("jobs.location.search", "jobs.location", .text),
        c("jobs.insights.layout", "jobs.insights", .choice, ["strip", "grid"]),
        c("jobs.insights.scatter.mode", "jobs.insights", .choice, ["chart", "table"]),
        c("jobs.note", "jobs.detail", .text),
        c("jobs.draft.question", "jobs.draft", .text),
        c("jobs.draft.words", "jobs.draft", .number),
        c("jobs.draft.text", "jobs.draft", .text),
        c("studio.pane", "studio", .choice, ["Page", "Coverage", "Versions"]),
        c("studio.version", "studio", .choice),
        c("studio.redraft.scope", "studio.redraft", .choice),
        c("studio.redraft.instruction", "studio.redraft", .text),
        c("audit.options.disagree", "audit.options", .number),
        c("audit.options.neighbours", "audit.options", .number),
        c("audit.options.engineering", "audit.options", .number),
        c("pipeline.run.all_boards", "pipeline.run", .toggle),
        c("pipeline.run.board_search", "pipeline.run", .text),
        c("pipeline.run.advance", "pipeline.run", .toggle),
        c("pipeline.run.cap_on", "pipeline.run", .toggle),
        c("pipeline.run.cap", "pipeline.run", .number),
        c("pipeline.run.workers_on", "pipeline.run", .toggle),
        c("pipeline.run.workers", "pipeline.run", .number),
        c("pipeline.run.us_first", "pipeline.run", .toggle),
        c("pipeline.run.digest", "pipeline.run", .toggle),
        c("pipeline.schedule.on", "pipeline.schedule", .toggle, labs: true),
        c("pipeline.board.problems_only", "pipeline.last_run", .toggle),
        c("pipeline.doctor.budget", "pipeline.doctor.confirm", .number),
        c("answers.search", "answers", .text),
        c("answers.edit.text", "answers.edit", .text),
        c("answers.add.question", "answers.add", .text),
        c("answers.add.kind", "answers.add", .choice, ["text", "textarea", "email", "tel", "url", "number", "date", "select", "radio", "checkbox"]),
        c("answers.add.text", "answers.add", .text),
        c("answers.draft.question", "answers.draft", .text),
        c("answers.draft.company", "answers.draft", .text),
        c("answers.draft.title", "answers.draft", .text),
        c("answers.draft.words", "answers.draft", .number),
        c("answers.draft.posting", "answers.draft", .text),
        c("answers.draft.text", "answers.draft", .text),
        c("answers.duplicates.keep", "answers.duplicates", .choice),
        c("answers.duplicates.answer", "answers.duplicates", .choice),
        c("browsers.chrome.extension_id", "browsers.chrome", .text),
        c("browsers.chrome.allow_unpacked", "browsers.chrome", .toggle, labs: true),
        c("settings.self_id.capture", "settings.self_id", .toggle, labs: true),
        c("settings.sites.host", "settings.sites", .text),
        c("settings.vani.half_life", "settings.vani", .number),
        c("settings.motivation.notes", "settings.motivation", .text),
        c("settings.exclusions.titles", "settings.exclusions", .text),
        c("settings.exclusions.title_unless", "settings.exclusions", .text),
        c("settings.exclusions.companies", "settings.exclusions", .text),
        c("settings.exclusions.locations", "settings.exclusions", .text),
        c("settings.exclusions.only_locations", "settings.exclusions", .text),
        c("settings.exclusions.descriptions", "settings.exclusions", .text),
        c("settings.bank.include_contacts", "settings.bank", .toggle),
        c("settings.models.decision_provider", "settings.models", .choice),
        c("settings.models.decision_model", "settings.models", .text),
        c("settings.models.llm_provider", "settings.models", .choice),
        c("settings.models.draft_model", "settings.models", .text),
        c("settings.models.triage_model", "settings.models", .text),
        c("settings.models.input_price", "settings.models", .number),
        c("settings.models.output_price", "settings.models", .number),
        c("settings.models.workflows_shown", "settings.models", .toggle),
        c("settings.models.workflow_provider", "settings.models", .choice),
        c("settings.models.catalog.search", "settings.models.catalog", .text),
        c("settings.models.catalog.model", "settings.models.catalog", .choice),
        c("settings.models.provider.template", "settings.models.provider", .choice, ["custom", "xai", "ollama", "lmStudio"]),
        c("settings.models.provider.name", "settings.models.provider", .text),
        c("settings.models.provider.address", "settings.models.provider", .text),
        c("settings.models.provider.needs_key", "settings.models.provider", .toggle),
        c("settings.models.provider.api", "settings.models.provider", .choice, ["openai_compat", "anthropic", "gemini", "decisions"]),
        c("settings.models.provider.advanced", "settings.models.provider", .toggle),
        c("setup.step", "setup", .choice, ["watchlist", "target", "models", "verify"]),
        c("setup.ats", "setup.watchlist", .choice, ["gh", "lv", "ab", "sr", "rp", "wk"]),
        c("setup.token", "setup.watchlist", .text),
        c("setup.company", "setup.watchlist", .text),
        c("setup.identifying_words", "setup.target", .text),
        c("setup.target_summary", "setup.target", .text),
    ]

    private static let actionList: [Action] = [
        a("home.refresh", "home", "Read the overview again"),
        a("jobs.reload", "jobs", "List the postings again"),
        a("jobs.clear_filters", "jobs", "Clear every filter and the search text"),
        a("jobs.export", "jobs", "Export the listed roles to the out folder"),
        a("jobs.select_top", "jobs", "Select the first five listed roles"),
        a("jobs.back_to_top", "jobs", "Scroll the list to its first role"),
        a("jobs.selection.clear", "jobs.selection", "Clear the selection"),
        a("jobs.batch.start", "jobs.selection", "Ask what re-triaging the selection would cost"),
        a("jobs.batch.run", "jobs.batch.confirm", "Confirm and run the batch re-triage"),
        a("jobs.save", "jobs.detail", "Mark the open role saved, or clear the mark"),
        a("jobs.mark_applied", "jobs.detail", "Mark the open role applied, or clear the mark"),
        a("jobs.hide", "jobs.detail", "Hide the open role, or show it again"),
        a("jobs.save_note", "jobs.detail", "Save the note as written"),
        a("jobs.retriage.start", "jobs.detail", "Ask what re-triaging the open role would cost"),
        a("jobs.retriage.run", "jobs.retriage.confirm", "Confirm and run the re-triage"),
        a("resume.build", "jobs.detail", "Ask what a tailored resume would cost"),
        a("resume.confirm", "jobs.resume.confirm", "Confirm and build the resume"),
        a("resume.use", "jobs.detail", "Use the current resume for this role"),
        a("resume.open_studio", "jobs.detail", "Open Resume Studio for the open role"),
        a("cover.build", "jobs.detail", "Build a cover letter for the open role"),
        a("jobs.draft.run", "jobs.draft", "Draft the answer"),
        a("studio.preview", "studio", "Render the draft"),
        a("studio.fit", "studio", "Fit the draft to one page"),
        a("studio.use", "studio", "Use this version for the role"),
        a("studio.reset", "studio", "Drop unsaved edits"),
        a("studio.refresh", "studio", "Read the stored versions again"),
        a("studio.revalidate", "studio", "Check the stored version again"),
        a("studio.redraft.run", "studio.redraft", "Run the redraft"),
        a("audit.start", "audit", "Draw a new audit"),
        a("audit.yes", "audit", "Answer yes for the role shown"),
        a("audit.maybe", "audit", "Answer maybe for the role shown"),
        a("audit.no", "audit", "Answer no for the role shown"),
        a("audit.skip", "audit", "Answer skip for the role shown"),
        a("audit.options.defaults", "audit.options", "Put back Vani's own draw sizes"),
        a("pipeline.refresh", "pipeline", "Read the status again"),
        a("pipeline.run.start", "pipeline.run", "Start the run as set"),
        a("pipeline.run.stop", "pipeline", "Stop the run in progress"),
        a("pipeline.doctor.estimate", "pipeline.doctor", "Estimate a doctor review"),
        a("pipeline.doctor.run", "pipeline.doctor.confirm", "Confirm and run the doctor review"),
        a("answers.add.save", "answers.add", "Save the new answer"),
        a("answers.edit.save", "answers.edit", "Save the change"),
        a("answers.draft.run", "answers.draft", "Draft the answer"),
        a("answers.draft.save", "answers.draft", "Save the draft to the bank"),
        a("activity.export", "activity", "Export the activity log to the out folder"),
        a("browsers.refresh", "browsers", "Check the extensions again"),
        a("browsers.chrome.connect", "browsers.chrome", "Write the Chrome connector files under the demo home"),
        a("browsers.chrome.disconnect", "browsers.chrome", "Remove the Chrome connector files"),
        a("settings.models.save", "settings.models", "Save the model settings"),
        a("settings.bank.export", "settings.bank", "Export the answers to the out folder"),
        a("settings.support.bundle", "settings.support", "Save a diagnostic bundle to the out folder"),
        a("setup.next", "setup", "Go to the next step"),
        a("setup.back", "setup", "Go to the previous step"),
        a("setup.add_board", "setup.watchlist", "Add the board typed in"),
        a("setup.fetch", "setup.verify", "Fetch one board"),
        a("setup.finish", "setup.verify", "Finish the wizard"),
    ]

    private static let anchorList: [Anchor] = [
        n("app.sidebar", "home"),
        n("home.content", "home", .region),
        n("audit.content", "audit", .region),
        n("pipeline.content", "pipeline", .region),
        n("answers.content", "answers", .region),
        n("activity.content", "activity", .region),
        n("browsers.content", "browsers", .region),
        n("settings.content", "settings", .region),
        n("home.tiles", "home"),
        n("jobs.list", "jobs", .region),
        n("jobs.first_row", "jobs"),
        n("jobs.filter_button", "jobs"),
        n("jobs.view_picker", "jobs"),
        n("jobs.insights.charts", "jobs.insights", .region),
        n("jobs.detail.content", "jobs.detail", .region),
        n("jobs.detail.header", "jobs.detail"),
        n("jobs.detail.actions", "jobs.detail"),
        n("audit.card", "audit"),
        n("audit.verdicts", "audit"),
        n("pipeline.health", "pipeline"),
        n("pipeline.run_button", "pipeline"),
        n("answers.list", "answers"),
        n("activity.list", "activity"),
        n("studio.outline", "studio", .region),
        n("studio.pane.content", "studio"),
        n("studio.toolbar", "studio"),
        n("setup.content", "setup", .region),
        n("setup.steps", "setup"),
        n("home.top_roles", "home"),
        n("home.pipeline", "home"),
        n("home.activity", "home"),
        n("jobs.insights.scatter", "jobs.insights"),
        n("jobs.insights.fit", "jobs.insights"),
        n("jobs.insights.skills", "jobs.insights"),
        n("jobs.insights.age", "jobs.insights"),
        n("jobs.insights.keywords", "jobs.insights"),
        n("jobs.insights.companies", "jobs.insights"),
        n("jobs.insights.pay", "jobs.insights"),
        n("jobs.insights.places", "jobs.insights"),
        n("jobs.detail.apply", "jobs.detail"),
        n("jobs.detail.resume", "jobs.detail"),
        n("jobs.detail.reasons", "jobs.detail"),
        n("jobs.detail.retriage", "jobs.detail"),
        n("jobs.detail.ranking", "jobs.detail"),
        n("jobs.detail.keywords", "jobs.detail"),
        n("jobs.detail.postings", "jobs.detail"),
        n("jobs.detail.facts", "jobs.detail"),
        n("jobs.detail.note", "jobs.detail"),
        n("jobs.detail.description", "jobs.detail"),
        n("pipeline.schedule", "pipeline"),
        n("pipeline.last_run", "pipeline"),
        n("pipeline.doctor", "pipeline"),
        n("pipeline.spend", "pipeline"),
        n("pipeline.ledger", "pipeline"),
        n("pipeline.config", "pipeline"),
        n("browsers.safari", "browsers"),
        n("browsers.chrome", "browsers"),
        n("browsers.chrome.allow_unpacked", "browsers"),
        n("settings.self_id", "settings"),
        n("settings.sites", "settings"),
        n("settings.vani", "settings"),
        n("settings.guided", "settings"),
        n("settings.models", "settings"),
        n("settings.motivation", "settings"),
        n("settings.exclusions", "settings"),
        n("settings.agent", "settings"),
        n("settings.bank", "settings"),
        n("settings.support", "settings"),
        n("settings.privacy", "settings"),
    ]
}
