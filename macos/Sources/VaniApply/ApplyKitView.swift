import AppKit
import Combine
import SwiftUI
import VaniApplyKit

/// The Apply kit card for the Jobs detail pane: the steps from reading a role to having
/// applied, each backed by something the app already does.
///
///  1. Draft answers   DraftSheet, opened with this job's company, title and description.
///  2. Attach resume   The resume saved for this job, opened in Preview. Choosing another
///                     file still happens in the browser popup (ApplyKit.resumeNote).
///  3. Open & Fill     The apply link when it differs from the posting; Fill runs in the browser.
///  4. Mark applied    JobsModel.setMark.
struct ApplyKitView: View {
    let job: Job
    /// The description the detail pane loaded; a list row's `job` may not carry one.
    var description: String? = nil

    /// Optional: a host that shows Jobs without the answer bank (the UI-test host) has no
    /// AppModel. The bank then reads as unavailable, never as empty, and drafting is off.
    @Environment(AppModel.self) private var model: AppModel?
    @Environment(JobsModel.self) private var jobs
    @State private var drafting = false
    @State private var marking = false
    @State private var listed: [ResumeStore.Listed] = []
    @State private var matched: ResumeStore.Listed?
    @State private var legacyCandidates: [ResumeStore.Listed] = []
    @State private var loaded = false
    @State private var resumeError: String?
    @State private var resumeUserError: UserFacingError?
    @State private var opening = false
    @State private var reusingLegacy = false
    @State private var openError: String?
    @State private var openUserError: UserFacingError?
    @State private var lastOpenedItem: ResumeStore.Listed?
    @State private var showingSaved = false

    private var answers: Reading<ApplyKit.AnswerCounts> {
        guard let model else { return .failed("the answer bank is not open in this window") }
        if let e = model.storeError { return .failed(e) }
        let all = model.answers
        return .ready(.init(total: all.count, review: all.filter(\.review).count))
    }

    private var resumePresence: ApplyKit.ResumePresence {
        if let resumeError { return .unavailable(resumeError) }
        if !loaded { return .unknown }
        if let matched { return .saved(matched.name) }
        return .none
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Label("Apply kit", systemImage: "paperplane").font(.headline)
            ForEach(ApplyKit.steps(job: job, answers: answers, resume: resumePresence)) { step in
                row(step)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .cardStyle()
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Apply kit for \(job.shareSubject)")
        .sheet(isPresented: $drafting) {
            let p = ApplyKit.draftPrefill(job, description: description)
            DraftSheet(company: p.company, title: p.title, posting: p.posting)
        }
        .sheet(isPresented: $showingSaved) {
            SavedResumesSheet(items: listed, opening: opening, error: $openError, open: openListed)
        }
        .task(id: resumeTaskID) { await reloadResumes() }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            guard !opening else { return }
            Task { await reloadResumes() }
        }
        .onReceive(NotificationCenter.default.publisher(for: .vaniResumeBound).receive(on: DispatchQueue.main)) { note in
            guard !opening, boundForThisJob(note) else { return }
            Task { await reloadResumes() }
        }
    }

    private var resumeTaskID: String { "\(job.key)|\(job.url ?? "")|\(job.applyURL ?? "")" }

    /// This job's tailored resume summary: the full one once shown, the list's copy until then.
    private var tailoredSummary: ResumeSummary? {
        ResumeKnowledge.of(detail: jobs.detail?.key == job.key ? jobs.detail : nil, job: job, detailFailed: false).summary
    }

    /// A resume was bound (Resume Studio's Use, or a browser's popup in this process): read the store again
    /// when it was for one of this job's addresses.
    private func boundForThisJob(_ note: Notification) -> Bool {
        guard let keys = note.userInfo?[ResumeBinding.keysUserInfoKey] as? [String] else { return true }
        let mine = ResumeBinding.targets(url: job.url, applyURL: job.applyURL).keys
        return keys.contains { mine.contains($0) }
    }

    @ViewBuilder
    private func row(_ step: ApplyKit.Step) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            marker(step)
            VStack(alignment: .leading, spacing: 4) {
                Text(step.title).font(.subheadline.weight(.medium))
                detail(step)
            }
            Spacer(minLength: 0)
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Step \(step.number): \(step.title)")
    }

    private func marker(_ step: ApplyKit.Step) -> some View {
        Group {
            switch step.state {
            case .done:
                Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
                    .accessibilityLabel("Step \(step.number), done")
            case .unavailable:
                Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    .accessibilityLabel("Step \(step.number), could not be checked")
            case .todo, .manual:
                Image(systemName: "\(step.number).circle").foregroundStyle(.secondary)
                    .accessibilityLabel("Step \(step.number)")
            }
        }
        .frame(width: 18)
    }

    @ViewBuilder
    private func detail(_ step: ApplyKit.Step) -> some View {
        switch step.number {
        case 1:
            if case let .unavailable(why) = step.state {
                Text("The saved answers could not be read: \(why)").font(.caption).foregroundStyle(.orange)
                    .fixedSize(horizontal: false, vertical: true)
            } else if case let .ready(c) = answers {
                Text(c.line).font(.caption).foregroundStyle(.secondary)
            }
            Button("Draft an answer with Claude…") { drafting = true }
                .controlSize(.small)
                .disabled(model == nil || model?.storeError != nil)
                .help("Draft a long free-text answer with Claude from this posting, then save it as a review-flagged answer")
        case 2:
            Text(ApplyKit.resumeNote).font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            switch resumePresence {
            case .unknown:
                Text("Checking saved resumes…").font(.caption).foregroundStyle(.secondary)
            case let .unavailable(why):
                InlineErrorBanner(
                    error: resumeUserError ?? UserFacingError(message: "Saved resumes could not be read: \(why)", canRetry: true),
                    onRetry: { Task { await reloadResumes() } },
                    onDismiss: {
                        resumeError = nil
                        resumeUserError = nil
                    }
                )
            case .none:
                Text(listed.isEmpty ? "No resume is saved yet." : "No resume is saved for this posting.")
                    .font(.caption).foregroundStyle(.secondary)
                if !legacyCandidates.isEmpty {
                    VStack(alignment: .leading, spacing: 4) {
                        Text("Earlier shared Workday resume (not auto-matched — may belong to another same-title opening):")
                            .font(.caption).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        ForEach(legacyCandidates, id: \.key) { item in
                            Text(verbatim: ApplyKit.resumeDetail(name: item.name, bytes: item.bytes, pickedAt: item.pickedAt))
                                .font(.caption)
                                .fixedSize(horizontal: false, vertical: true)
                            HStack(spacing: 8) {
                                Button(reusingLegacy ? "Copying…" : "Use for this job") { reuseLegacy(item) }
                                    .controlSize(.small)
                                    .disabled(reusingLegacy || opening)
                                    .help("Copy this legacy resume onto this job's posting key without altering the older shared binding")
                                Button(opening ? "Opening…" : "View") { openListed(item) }
                                    .controlSize(.small)
                                    .disabled(opening || reusingLegacy)
                                    .help("Open this legacy resume in Preview")
                            }
                        }
                    }
                    .accessibilityIdentifier("applykit.legacyResumes")
                }
            case .saved:
                if let matched {
                    Text(verbatim: ApplyKit.resumeDetail(name: matched.name, bytes: matched.bytes, pickedAt: matched.pickedAt))
                        .font(.caption)
                        .fixedSize(horizontal: false, vertical: true)
                    Button(opening ? "Opening…" : "View resume") { openListed(matched) }
                        .controlSize(.small)
                        .disabled(opening)
                        .help("Open this job's resume in Preview")
                }
            }
            // The tailored resume (Resume Studio): the version in use is the one attached, one built but not
            // in use is offered, and a used version the browsers have no copy of is said, not shown as attached.
            if let line = ResumeCardPresentation.applyKitLine(for: tailoredSummary, browserCopy: matched != nil) {
                Text(verbatim: line).font(.caption)
                    .foregroundStyle(matched == nil && (tailoredSummary?.used ?? 0) > 0 ? Color.orange : Color.primary)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("applykit.tailored")
            }
            if jobs.resume.isAvailable, case let .available(v) = ResumeCardPresentation.card(for: tailoredSummary).use {
                Button("Use v\(v) for this job") { jobs.resume.use(job, version: v) }
                    .controlSize(.small)
                    .disabled(jobs.resume.blockedReason(for: job) != nil)
                    .help("Check this tailored version afresh, then save it for the browsers under this job's addresses.")
                    .accessibilityIdentifier("applykit.useTailored")
            }
            if !listed.isEmpty {
                Button("Saved resumes (\(listed.count))") { showingSaved = true }
                    .controlSize(.small)
                    .help("Every resume saved for a job, including ones this posting did not match")
            }
            if let shownOpenError = openError {
                InlineErrorBanner(
                    error: openUserError ?? UserFacingError(message: shownOpenError, canRetry: lastOpenedItem != nil),
                    onRetry: lastOpenedItem.map { item in { openListed(item) } },
                    onDismiss: {
                        openError = nil
                        openUserError = nil
                    }
                )
            }
        case 3:
            if let link = ApplyKit.distinctApplyLink(job) {
                Button("Open application page") { NSWorkspace.shared.open(link) }
                    .controlSize(.small)
                    .help("Open the application form in your browser, then press Fill in the Vani Apply extension")
            } else {
                Text("Open the posting above, go to its application form, then press Fill in the Vani Apply extension.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        default:
            if step.state == .done {
                Text("Marked applied").font(.caption).foregroundStyle(.secondary)
            } else {
                Button(marking ? "Marking…" : "Mark applied") { mark() }
                    .controlSize(.small)
                    .disabled(marking)
                    .help("Record that you applied to this job")
            }
        }
    }

    private func mark() {
        guard !marking else { return }
        marking = true
        Task {
            await jobs.setMark(job.key, .applied)
            marking = false
        }
    }

    private func reloadResumes() async {
        openError = nil
        openUserError = nil
        guard let model, model.storeError == nil, let dir = model.store?.directory else {
            listed = []
            matched = nil
            legacyCandidates = []
            loaded = true
            let msg = model?.storeError ?? "the answer bank is not open in this window"
            resumeError = msg
            resumeUserError = UserFacingError(message: "Saved resumes could not be read: \(msg)", canRetry: true)
            return
        }
        let urls = [job.url, job.applyURL].compactMap { $0 }
        let result = await BlockingWork.run { () throws -> (ResumeStore.Listed?, [ResumeStore.Listed], [ResumeStore.Listed]) in
            let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))
            let all = try resumes.catalog()
            let hit = ResumeStore.match(urls: urls, listed: all)
            let legacy = hit == nil ? ResumeStore.ambiguousLegacyMatches(urls: urls, listed: all) : []
            return (hit, legacy, all)
        }
        switch result {
        case let .success((hit, legacy, all)):
            matched = hit
            legacyCandidates = legacy
            listed = all
            resumeError = nil
            resumeUserError = nil
            loaded = true
        case let .failure(error):
            matched = nil
            legacyCandidates = []
            listed = []
            let mapped = UserFacingErrorMapper.map(error)
            resumeError = mapped.message
            resumeUserError = UserFacingError(
                message: "Saved resumes could not be read: \(mapped.message)",
                technicalDetail: mapped.technicalDetail,
                canRetry: mapped.canRetry,
                recoveryHint: mapped.recoveryHint
            )
            loaded = true
        }
    }

    private func reuseLegacy(_ item: ResumeStore.Listed) {
        guard !reusingLegacy, let store = model?.store else { return }
        let targets = ResumeBinding.targets(url: job.url, applyURL: job.applyURL)
        guard !targets.keys.isEmpty else {
            openError = targets.skipped.first ?? "this job has no address a browser resume can be saved under"
            return
        }
        reusingLegacy = true
        openError = nil
        let key = item.key
        Task {
            let result = await BlockingWork.run { () throws -> Void in
                let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes", isDirectory: true))
                guard let got = try resumes.get(key: key) else {
                    throw OpenFailure(message: "that resume is no longer saved")
                }
                _ = try ResumeBinding.bind(data: got.data, name: got.entry.name, keys: targets.keys, resumes: resumes, store: store, source: .app)
            }
            reusingLegacy = false
            switch result {
            case .success:
                await reloadResumes()
            case let .failure(error):
                openError = String(describing: error)
            }
        }
    }

    private func openListed(_ item: ResumeStore.Listed) {
        guard !opening, let dir = model?.store?.directory else { return }
        opening = true
        openError = nil
        openUserError = nil
        lastOpenedItem = item
        let key = item.key
        Task {
            let result = await BlockingWork.run { () throws -> URL in
                let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))
                guard let got = try resumes.get(key: key) else {
                    throw OpenFailure(message: "that resume is no longer saved")
                }
                // The name just read with the bytes, not the one the list was showing.
                return try ResumeStore.previewCopy(name: got.entry.name, data: got.data)
            }
            opening = false
            switch result {
            case let .success(url):
                if !NSWorkspace.shared.open(url) {
                    openError = "Preview did not open the resume"
                    openUserError = UserFacingError(message: "Preview did not open the resume.", canRetry: true)
                }
            case let .failure(error):
                let mapped = UserFacingErrorMapper.map(error)
                openError = mapped.message
                openUserError = mapped
            }
        }
    }
}

/// A resume the list still names, whose file the store no longer has.
private struct OpenFailure: Error, CustomStringConvertible {
    var message: String
    var description: String { message }
}

/// Every resume in the store, so a key that does not match this job still leaves the file reachable.
private struct SavedResumesSheet: View {
    let items: [ResumeStore.Listed]
    let opening: Bool
    @Binding var error: String?
    let open: (ResumeStore.Listed) -> Void

    var body: some View {
        AdaptiveModalSheet(
            minWidth: 420,
            idealWidth: 520,
            minHeight: 280,
            idealHeight: 400,
            dismissLabel: "Done"
        ) {
            Text("Saved resumes").font(.headline)
            Text("Each file is the resume chosen for one job. Open it in Preview and check it before you submit.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        } content: {
            // Shown here, but no error scope: this sheet never captured AppModel errors.
            if let message = error {
                InlineErrorBanner(message: message) { error = nil }
            }
            ForEach(items, id: \.key) { item in
                HStack(alignment: .firstTextBaseline) {
                    Text(verbatim: ApplyKit.resumeDetail(name: item.name, bytes: item.bytes, pickedAt: item.pickedAt))
                        .font(.callout)
                        .lineLimit(2)
                    Spacer(minLength: 8)
                    Button("View") { open(item) }
                        .controlSize(.small)
                        .disabled(opening)
                }
            }
        } footerLeading: {
            Text("Esc to close")
                .font(.caption)
                .foregroundStyle(.secondary)
        }
    }
}
