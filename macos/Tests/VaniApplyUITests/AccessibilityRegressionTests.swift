import ApplicationServices
import Foundation
import XCTest
import VaniApplyKit

/// AX tree regression checks over the Jobs tab (`JobsTabHost`) and Resume Studio
/// (`ResumeStudioHost`): verifies that icon-only buttons, active filter chips, overflow
/// menus, selection traits, Apply Kit step containers, Insights chart controls, Resume
/// Studio override/redraft fields, disclosure toggles, and bound reorder controls expose
/// clear AX labels, values, enabled states, and traits.
final class AccessibilityRegressionTests: XCTestCase {
    private var session: JobsTabSession?
    private var studioSession: ResumeStudioSession?

    override func tearDown() {
        session?.close()
        session = nil
        studioSession?.close()
        studioSession = nil
        super.tearDown()
    }

    private func startStudio() throws -> ResumeStudioSession {
        let s = try ResumeStudioSession(fixture: ResumeStudioFixture(self))
        studioSession = s
        try s.waitForState("Resume Studio loaded") { $0.loaded && $0.shownVersion == 3 }
        return s
    }

    private func start() throws -> JobsTabSession {
        let s = try JobsTabSession(fixture: JobsFixture(self))
        session = s
        try s.waitForState("the first list") { $0.jobs == JobsFixture.standardOrder }
        return s
    }

    private func selectRole(_ s: JobsTabSession, key: String, title: String) throws {
        let list = try s.element("the job list") { $0.role == kAXOutlineRole || $0.role == kAXTableRole }
        let text = try XCTUnwrap(
            list.all(limit: 1000) {
                $0.role == kAXStaticTextRole && (($0.attribute(kAXValueAttribute) as? String)?.hasPrefix(title + ",") ?? false)
            }.first,
            "no row for \(key)"
        )
        let row = try XCTUnwrap(text.ancestor(role: kAXRowRole), "the \(title) text is in no row")
        try s.select(row, "the \(title) row")
        try s.waitForState("\(key) open") { $0.selection == key }
    }

    private func showInsights(_ s: JobsTabSession) throws {
        let toggle = try s.element("the Insights toolbar toggle") {
            ($0.title == "Insights" || $0.label == "Insights") && $0.role != kAXStaticTextRole && $0.role != kAXMenuItemRole
        }
        try s.press(toggle, "Insights")
        try s.waitForState("Insights open with stats") { $0.showInsights && $0.stats }
    }

    func testJobsDetailIconButtonsOverflowMenuAndInputsHaveNonEmptyLabels() throws {
        let s = try start()
        try selectRole(s, key: "fx:alpha:1", title: "Platform Engineer")

        let copyTitle = try s.element("Copy job title button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Copy job title"
        }
        XCTAssertFalse(copyTitle.accessibleName.isEmpty)
        let copyTitleFrame = try XCTUnwrap(copyTitle.frame, "Copy job title button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            copyTitleFrame.width,
            28,
            "Copy job title hit target width must be at least 28pt, got \(copyTitleFrame.width)"
        )
        XCTAssertGreaterThanOrEqual(
            copyTitleFrame.height,
            28,
            "Copy job title hit target height must be at least 28pt, got \(copyTitleFrame.height)"
        )

        let moreMenu = try s.element("More actions overflow menu") {
            $0.accessibleName == "More actions"
        }
        XCTAssertFalse(moreMenu.accessibleName.isEmpty)

        let unlabeledButtons = s.unlabeledButtons()
        XCTAssertTrue(
            unlabeledButtons.isEmpty,
            "found unlabeled buttons: \(unlabeledButtons.map { "\($0.role) id=\($0.identifier) help=\($0.help)" })"
        )

        let unlabeledInputs = s.unlabeledTextInputs()
        XCTAssertTrue(
            unlabeledInputs.isEmpty,
            "found unlabeled text inputs: \(unlabeledInputs.map { "\($0.role) id=\($0.identifier)" })"
        )
    }

    func testActiveFilterChipRemoveButtonExposesLabelAndClearsFilter() throws {
        let s = try start()
        let filter = try s.element("the toolbar Filter menu") { $0.role == kAXMenuButtonRole && $0.title.hasPrefix("Filter") }
        try s.press(filter, "Filter")
        let label = JobsFixture.strongFitLabel
        let item = try s.element("the \(label) item") { $0.role == kAXMenuItemRole && $0.title == label }
        try s.press(item, label)
        try s.waitForState("fits [strong_fit]") { $0.fits == ["strong_fit"] }

        let removeChip = try s.element("Remove filter chip button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Remove filter: \(label)"
        }
        let chipFrame = try XCTUnwrap(removeChip.frame, "Remove filter chip button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            chipFrame.width,
            24,
            "Remove filter chip hit target width must be at least 24pt, got \(chipFrame.width)"
        )
        XCTAssertGreaterThanOrEqual(
            chipFrame.height,
            24,
            "Remove filter chip hit target height must be at least 24pt, got \(chipFrame.height)"
        )
        try s.press(removeChip, "Remove filter: \(label)")
        try s.waitForState("fits cleared") { $0.fits.isEmpty }
    }

    func testViewSwitcherClearsSelectedTraitWhenSwitchingTabs() throws {
        let s = try start()
        let isNewTab: (AX) -> Bool = {
            $0.role == kAXButtonRole && ($0.accessibleName == "New" || $0.accessibleName.hasPrefix("New ("))
        }
        let isAllTab: (AX) -> Bool = {
            $0.role == kAXButtonRole && ($0.accessibleName == "All" || $0.accessibleName.hasPrefix("All ("))
        }

        let newTab = try s.element("New view tab", isNewTab)
        let allTab = try s.element("All view tab", isAllTab)
        XCTAssertTrue(newTab.isSelected, "initial New view tab must report .isSelected")
        XCTAssertFalse(allTab.isSelected, "inactive All view tab must not report .isSelected")

        try s.press(allTab, "All view tab")
        let selectedAllTab = try s.element("selected All view tab") { isAllTab($0) && $0.isSelected }
        XCTAssertTrue(selectedAllTab.isSelected, "active All view tab must report .isSelected")

        let deselectedNewTab = try s.element("deselected New view tab") { isNewTab($0) && !$0.isSelected }
        XCTAssertFalse(deselectedNewTab.isSelected, "deselected New view tab must clear .isSelected")
    }

    func testMarkButtonExposesSelectedTraitWhenActive() throws {
        let s = try start()
        try s.fixture.setWriteReply("fx:alpha:1", mark: "saved")
        try selectRole(s, key: "fx:alpha:1", title: "Platform Engineer")

        let saveButton = try s.element("Save mark button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Save"
        }
        XCTAssertFalse(saveButton.isSelected, "unsaved role should not report selected trait")

        try s.press(saveButton, "Save")
        let savedButton = try s.element("Saved mark button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Saved"
        }
        XCTAssertTrue(savedButton.isSelected, "saved role must report selected trait")

        try s.fixture.setWriteReply("fx:alpha:1", mark: nil)
        try s.press(savedButton, "Saved")
        let clearedButton = try s.element("Cleared Save mark button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Save"
        }
        XCTAssertFalse(clearedButton.isSelected, "cleared mark must clear selected trait")
    }

    func testApplyKitStepRowsContainSeparateChildButtons() throws {
        let s = try start()
        try selectRole(s, key: "fx:alpha:1", title: "Platform Engineer")

        let applyKit = try s.element("Apply kit container") {
            $0.label.hasPrefix("Apply kit for ")
        }
        let step1 = try s.element("Apply kit step 1 container") {
            $0.label.hasPrefix("Step 1:")
        }
        let draftButton = step1.first(limit: 50) {
            $0.role == kAXButtonRole && $0.accessibleName == "Draft an answer with Claude…"
        }
        XCTAssertNotNil(draftButton, "Step 1 must expose its button as a separate child, not collapsed via .combine:\n\(applyKit.dump(limit: 80))")

        let step4 = try s.element("Apply kit step 4 container") {
            $0.label.hasPrefix("Step 4:")
        }
        let markAppliedButton = step4.first(limit: 50) {
            $0.role == kAXButtonRole && $0.accessibleName == "Mark applied"
        }
        XCTAssertNotNil(markAppliedButton, "Step 4 must expose Mark applied as a separate child:\n\(applyKit.dump(limit: 80))")
    }

    func testInsightsScatterPointsAndBarsAreAccessibleButtons() throws {
        let s = try start()
        try showInsights(s)

        let strongFitBar = try s.element("strong fit bar button") {
            $0.role == kAXButtonRole && $0.accessibleName.hasPrefix(JobsFixture.strongFitLabel + ":")
        }
        XCTAssertFalse(strongFitBar.accessibleName.isEmpty)

        let scatterPoint = try s.element("accessible scatter point for Platform Engineer") {
            $0.role == kAXButtonRole && $0.accessibleName.hasPrefix("Platform Engineer, Alpha Labs")
        }
        try s.press(scatterPoint, "Platform Engineer scatter point")
        try s.waitForState("selection fx:alpha:1") { $0.selection == "fx:alpha:1" }
    }

    func testInsightsLabeledBarsExposeSelectionTraitsAndFilterHints() throws {
        let s = try start()
        try showInsights(s)

        let isStrongFitBar: (AX) -> Bool = {
            $0.role == kAXButtonRole && $0.accessibleName.hasPrefix(JobsFixture.strongFitLabel + ":")
        }

        let strongFitBar = try s.element("strong fit bar button", isStrongFitBar)
        XCTAssertFalse(strongFitBar.isSelected, "unfiltered bar must not report .isSelected")
        XCTAssertFalse(
            strongFitBar.help.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "interactive LabeledBars button must expose a filter accessibility hint"
        )

        try s.press(strongFitBar, "strong fit bar")
        try s.waitForState("fits [strong_fit]") { $0.fits == ["strong_fit"] }

        let selectedBar = try s.element("selected strong fit bar button") { isStrongFitBar($0) && $0.isSelected }
        XCTAssertTrue(selectedBar.isSelected, "active fit bar must report .isSelected")

        try s.press(selectedBar, "strong fit bar to clear filter")
        try s.waitForState("fits cleared") { $0.fits.isEmpty }

        let clearedBar = try s.element("cleared strong fit bar button") { isStrongFitBar($0) && !$0.isSelected }
        XCTAssertFalse(clearedBar.isSelected, "deselected fit bar must clear .isSelected")
    }

    func testInsightsScatterPointAnnouncesRoleFitAndTableModeSyncsSelection() throws {
        let s = try start()
        try showInsights(s)

        let scatterPoint = try s.element("accessible scatter point for Platform Engineer") {
            $0.role == kAXButtonRole && $0.accessibleName.hasPrefix("Platform Engineer, Alpha Labs")
        }
        XCTAssertTrue(
            scatterPoint.accessibleName.contains("fit \(JobsFixture.strongFitLabel)"),
            "scatter point label must announce role_fit, got: \(scatterPoint.accessibleName)"
        )

        let presentationToggle = try s.element("Relevance × age presentation picker") {
            $0.identifier == "insights.scatter.presentation"
        }
        let tableOption = try XCTUnwrap(
            presentationToggle.first(limit: 20) { $0.accessibleName == "Table" || $0.title == "Table" },
            "Relevance × age presentation picker must expose Table option"
        )
        try s.press(tableOption, "Table presentation mode")

        let gammaRow = try s.element("scatter table row for Site Reliability Engineer") {
            $0.role == kAXButtonRole && $0.identifier == "insights.scatter.row.fx:gamma:3"
        }
        XCTAssertTrue(
            gammaRow.accessibleName.contains("Site Reliability Engineer"),
            "table row must announce job title, got: \(gammaRow.accessibleName)"
        )
        XCTAssertTrue(
            gammaRow.accessibleName.contains("fit "),
            "table row must announce fit tier, got: \(gammaRow.accessibleName)"
        )
        let rowFrame = try XCTUnwrap(gammaRow.frame, "scatter table row must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            rowFrame.height,
            24,
            "scatter table row hit target height must be at least 24pt, got \(rowFrame.height)"
        )

        try s.press(gammaRow, "Site Reliability Engineer table row")
        try s.waitForState("selection fx:gamma:3 from table") { $0.selection == "fx:gamma:3" }

        let selectedGammaRow = try s.element("selected scatter table row for Site Reliability Engineer") {
            $0.role == kAXButtonRole && $0.identifier == "insights.scatter.row.fx:gamma:3" && $0.isSelected
        }
        XCTAssertTrue(selectedGammaRow.isSelected, "selected scatter table row must report .isSelected")
    }

    func testInsightsLabeledBarsMeetMinimumHitTargetHeight() throws {
        let s = try start()
        try showInsights(s)

        let strongFitBar = try s.element("strong fit bar button") {
            $0.role == kAXButtonRole && $0.accessibleName.hasPrefix(JobsFixture.strongFitLabel + ":")
        }
        let barFrame = try XCTUnwrap(strongFitBar.frame, "LabeledBars button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            barFrame.height,
            24,
            "interactive LabeledBars button height must be at least 24pt, got \(barFrame.height)"
        )
    }

    func testSkillsToBuildGapRowButtonsExposeHitTargetsAndSelectionTrait() throws {
        let s = try start()
        try showInsights(s)

        let kube = try s.element("Kubernetes gap disclosure button") {
            $0.role == kAXButtonRole && $0.label.hasPrefix("Kubernetes, infra,")
        }
        _ = AXUIElementPerformAction(kube.ref, "AXScrollToVisible" as CFString)
        let kubeFrame = try XCTUnwrap(kube.frame, "GapRow disclosure button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            kubeFrame.height,
            24,
            "GapRow disclosure button height must be at least 24pt, got \(kubeFrame.height)"
        )

        try s.click(kube, "Kubernetes gap disclosure button")
        let example = try s.element("Gamma example role button") {
            $0.role == kAXButtonRole && $0.label == "Open Site Reliability Engineer at Gamma Works"
        }
        let exampleFrame = try XCTUnwrap(example.frame, "GapRow example button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            exampleFrame.height,
            24,
            "GapRow example button height must be at least 24pt, got \(exampleFrame.height)"
        )
        XCTAssertFalse(example.isSelected, "unselected example role must not report .isSelected")

        try s.click(example, "Gamma example role button")
        try s.waitForState("selection fx:gamma:3 from GapRow") { $0.selection == "fx:gamma:3" }

        let selectedExample = try s.element("selected Gamma example role button") {
            $0.role == kAXButtonRole && $0.label == "Open Site Reliability Engineer at Gamma Works" && $0.isSelected
        }
        XCTAssertTrue(selectedExample.isSelected, "selected GapRow example role must report .isSelected")
    }

    func testPrivateNoteEditorExposesAccessibleLabel() throws {
        let s = try start()
        try selectRole(s, key: "fx:alpha:1", title: "Platform Engineer")

        let addNoteButton = try s.element("Add a private note button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Add a private note"
        }
        try s.press(addNoteButton, "Add a private note")

        let noteEditor = try s.element("Private note text editor") {
            $0.role == kAXTextAreaRole && $0.accessibleName == "Private note"
        }
        XCTAssertEqual(noteEditor.accessibleName, "Private note")

        let unlabeledInputs = s.unlabeledTextInputs()
        XCTAssertTrue(
            unlabeledInputs.isEmpty,
            "found unlabeled text inputs after opening note editor: \(unlabeledInputs.map { "\($0.role) id=\($0.identifier)" })"
        )
    }

    // MARK: Resume Studio

    func testResumeStudioButtonsAndTextInputsHaveNonEmptyLabelsIncludingOverridesAndRedraft() throws {
        let s = try startStudio()

        // projA has an existing title override, so its override fields are expanded on load.
        // Verify all 5 override fields expose their visible labels as accessibleName.
        for field in ResumeOverrideField.allCases {
            let input = try s.element("override field \(field.rawValue) for projA") {
                ($0.role == kAXTextFieldRole || $0.role == kAXTextAreaRole)
                    && $0.identifier == "studio.override.projA.\(field.rawValue)"
            }
            XCTAssertEqual(
                input.accessibleName,
                field.label,
                "override field \(field.rawValue) must expose its visible label"
            )
        }

        let unlabeledButtons = s.unlabeledButtons()
        XCTAssertTrue(
            unlabeledButtons.isEmpty,
            "found unlabeled buttons in Resume Studio: \(unlabeledButtons.map { "\($0.role) id=\($0.identifier) help=\($0.help)" })"
        )

        let unlabeledInputs = s.unlabeledTextInputs()
        XCTAssertTrue(
            unlabeledInputs.isEmpty,
            "found unlabeled text inputs in Resume Studio: \(unlabeledInputs.map { "\($0.role) id=\($0.identifier) placeholder=\($0.placeholder)" })"
        )

        // Open the Redraft sheet and verify RedraftFormView exposes zero unlabeled controls
        // and that the instruction field exposes its visible label rather than only its prompt.
        try s.openRedraft()
        try s.waitForState("Redraft sheet open") { $0.isRedraftOpen }

        let instructionField = try s.element("redraft instruction field") {
            ($0.role == kAXTextFieldRole || $0.role == kAXTextAreaRole)
                && $0.identifier == "redraft.instruction"
        }
        XCTAssertEqual(instructionField.accessibleName, "Instruction (optional)")

        let redraftUnlabeledButtons = s.unlabeledButtons()
        XCTAssertTrue(
            redraftUnlabeledButtons.isEmpty,
            "found unlabeled buttons with Redraft open: \(redraftUnlabeledButtons.map { "\($0.role) id=\($0.identifier) help=\($0.help)" })"
        )

        let redraftUnlabeledInputs = s.unlabeledTextInputs()
        XCTAssertTrue(
            redraftUnlabeledInputs.isEmpty,
            "found unlabeled text inputs with Redraft open: \(redraftUnlabeledInputs.map { "\($0.role) id=\($0.identifier) placeholder=\($0.placeholder)" })"
        )

        try s.closeRedraft()
    }

    func testResumeStudioOverrideDisclosureButtonTransitionsExpandedAndCollapsedState() throws {
        let s = try startStudio()

        // job1 starts with no overrides, so its disclosure button is initially Collapsed.
        let collapsedToggle = try s.element("collapsed override toggle for job1") {
            $0.role == kAXButtonRole && $0.identifier == "studio.overrides.job1"
        }
        XCTAssertEqual(collapsedToggle.value, "Collapsed")
        XCTAssertFalse(collapsedToggle.isSelected, "a disclosure toggle must never report the selected trait")

        // Expanding reveals job1's override fields and updates the value; the selection trait stays off.
        try s.press(collapsedToggle, "Override ML Engineer fields")
        let expandedToggle = try s.element("expanded override toggle for job1") {
            $0.role == kAXButtonRole
                && $0.identifier == "studio.overrides.job1"
                && $0.value == "Expanded"
        }
        XCTAssertFalse(expandedToggle.isSelected, "an expanded disclosure toggle must not report the selected trait (VoiceOver would say selected)")

        let stackField = try s.element("job1 stack override field") {
            ($0.role == kAXTextFieldRole || $0.role == kAXTextAreaRole)
                && $0.identifier == "studio.override.job1.stack"
        }
        XCTAssertEqual(stackField.accessibleName, ResumeOverrideField.stack.label)

        // Pressing again collapses it back to Collapsed.
        try s.press(expandedToggle, "Override ML Engineer fields")
        let recollapsedToggle = try s.element("recollapsed override toggle for job1") {
            $0.role == kAXButtonRole
                && $0.identifier == "studio.overrides.job1"
                && $0.value == "Collapsed"
        }
        XCTAssertFalse(recollapsedToggle.isSelected, "a disclosure toggle must never report the selected trait")
    }

    func testResumeStudioReorderButtonsDisableAtSectionAndEntryBounds() throws {
        let s = try startStudio()

        // Reorderable sections are ["Projects", "Open Source"]:
        // Projects is first -> up disabled, down enabled.
        // Open Source is last -> up enabled, down disabled.
        let projectsUp = try s.element("Move Projects section up") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Projects section up"
        }
        let projectsDown = try s.element("Move Projects section down") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Projects section down"
        }
        XCTAssertFalse(projectsUp.isEnabled, "first reorderable section must disable Move up")
        XCTAssertTrue(projectsDown.isEnabled, "first reorderable section must enable Move down")

        let openSourceUp = try s.element("Move Open Source section up") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Open Source section up"
        }
        let openSourceDown = try s.element("Move Open Source section down") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Open Source section down"
        }
        XCTAssertTrue(openSourceUp.isEnabled, "last reorderable section must enable Move up")
        XCTAssertFalse(openSourceDown.isEnabled, "last reorderable section must disable Move down")

        // Experience has a single entry (job1 / "ML Engineer") -> both up and down disabled.
        let singleEntryUp = try s.element("Move ML Engineer up") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move ML Engineer up"
        }
        let singleEntryDown = try s.element("Move ML Engineer down") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move ML Engineer down"
        }
        XCTAssertFalse(singleEntryUp.isEnabled, "single entry must disable Move up")
        XCTAssertFalse(singleEntryDown.isEnabled, "single entry must disable Move down")

        // Add projB to Projects so Projects has ["projA" ("Compiler"), "projB" ("Project B")].
        try s.addEntry("projB", to: "Projects")
        try s.waitForState("projB added to Projects") { $0.entries["Projects"] == ["projA", "projB"] }

        let firstEntryUp = try s.element("Move Compiler up") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Compiler up"
        }
        let firstEntryDown = try s.element("Move Compiler down") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Compiler down"
        }
        XCTAssertFalse(firstEntryUp.isEnabled, "first entry in section must disable Move up")
        XCTAssertTrue(firstEntryDown.isEnabled, "first entry in two-entry section must enable Move down")

        let lastEntryUp = try s.element("Move Project B up") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Project B up"
        }
        let lastEntryDown = try s.element("Move Project B down") {
            $0.role == kAXButtonRole && $0.accessibleName == "Move Project B down"
        }
        XCTAssertTrue(lastEntryUp.isEnabled, "last entry in two-entry section must enable Move up")
        XCTAssertFalse(lastEntryDown.isEnabled, "last entry in section must disable Move down")
    }

    func testStaleRowsBannerExposesTryAgainButtonAndRecovers() throws {
        let s = try start()
        try s.fixture.breakListReply()

        let refreshButton = try s.element("Refresh toolbar button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Refresh"
        }
        try s.press(refreshButton, "Refresh")
        try s.waitForState("stale rows banner shown") { $0.error != nil && !$0.jobs.isEmpty }

        let tryAgain = try s.element("StaleRowsBanner Try Again button") {
            $0.role == kAXButtonRole && $0.accessibleName == "Try Again"
        }
        XCTAssertEqual(tryAgain.role, kAXButtonRole)
        XCTAssertEqual(tryAgain.accessibleName, "Try Again")

        try s.fixture.setListReply(JobsFixture.standardOrder, counts: ["new": 4, "all": 4])
        try s.press(tryAgain, "Try Again")
        try s.waitForState("stale rows recovered") { $0.error == nil && $0.jobs == JobsFixture.standardOrder }
    }

    func testResumeStudioPreviewsAndHiddenLabelControlsExposeAccessibleNames() throws {
        let s = try startStudio()

        let versionPicker = try s.element("Resume version picker") {
            $0.identifier == "studio.versions"
        }
        XCTAssertFalse(
            versionPicker.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "hidden-label version picker must expose a non-empty accessibility label"
        )

        let rightPanePicker = try s.element("Right pane picker") {
            $0.identifier == "studio.rightPane"
        }
        XCTAssertFalse(
            rightPanePicker.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "hidden-label right pane picker must expose a non-empty accessibility label"
        )

        let pdfPreview = try s.element("Fitted PDF preview") {
            $0.identifier == "studio.pdf"
        }
        XCTAssertFalse(
            pdfPreview.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "ResumePDFView must expose a non-empty accessibility label"
        )

        try s.openRedraft()
        try s.waitForState("Redraft sheet open") { $0.isRedraftOpen }

        let scopePicker = try s.element("Redraft scope picker") {
            $0.identifier == "redraft.scope"
        }
        XCTAssertFalse(
            scopePicker.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "hidden-label redraft scope picker must expose a non-empty accessibility label"
        )

        try s.closeRedraft()
    }

    func testFeedbackBannersExpose24ptHitTargetsAndAccessibleControls() throws {
        let s = try start()

        // 1. UndoToastBanner: separate child buttons (.accessibleInteractiveBanner), >= 24x24pt dismiss, Keep Open works.
        try s.showUndoToast()
        let undoDismiss = try s.element("Undo toast dismiss button") {
            $0.role == kAXButtonRole && $0.identifier == "feedback.undoDismiss"
        }
        let undoDismissFrame = try XCTUnwrap(undoDismiss.frame, "Undo toast dismiss button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            undoDismissFrame.width,
            24,
            "Undo toast dismiss hit target width must be at least 24pt, got \(undoDismissFrame.width)"
        )
        XCTAssertGreaterThanOrEqual(
            undoDismissFrame.height,
            24,
            "Undo toast dismiss hit target height must be at least 24pt, got \(undoDismissFrame.height)"
        )

        let keepOpen = try s.element("Undo toast Keep Open button") {
            $0.role == kAXButtonRole && $0.identifier == "feedback.undoKeepOpen"
        }
        try s.press(keepOpen, "Keep Open")
        _ = try s.element("Undo toast Kept Open button") {
            $0.role == kAXButtonRole && $0.identifier == "feedback.undoKeepOpen" && $0.accessibleName == "Kept Open"
        }
        try s.press(undoDismiss, "Dismiss undo toast")

        // 2. InlineErrorBanner: >= 24x24pt dismiss button and >= 24x24pt technical details Copy button.
        try s.showInlineErrorBanner()
        let errorDismiss = try s.element("Inline error dismiss button") {
            $0.role == kAXButtonRole && $0.identifier == "feedback.inlineErrorDismiss"
        }
        let errorDismissFrame = try XCTUnwrap(errorDismiss.frame, "Inline error dismiss button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            errorDismissFrame.width,
            24,
            "Inline error dismiss hit target width must be at least 24pt, got \(errorDismissFrame.width)"
        )
        XCTAssertGreaterThanOrEqual(
            errorDismissFrame.height,
            24,
            "Inline error dismiss hit target height must be at least 24pt, got \(errorDismissFrame.height)"
        )

        let detailsToggle = try s.element("Inline error Details disclosure") {
            ($0.role == kAXDisclosureTriangleRole || $0.role == kAXButtonRole || $0.role == kAXCheckBoxRole)
                && ($0.identifier == "feedback.inlineErrorDetails" || $0.accessibleName == "Details")
        }
        try s.press(detailsToggle, "Details")

        let copyButton = try s.element("Inline error Copy technical details button") {
            $0.role == kAXButtonRole && $0.identifier == "feedback.inlineErrorCopy"
        }
        let copyFrame = try XCTUnwrap(copyButton.frame, "Inline error Copy button must expose an AX frame")
        XCTAssertGreaterThanOrEqual(
            copyFrame.width,
            24,
            "Inline error Copy hit target width must be at least 24pt, got \(copyFrame.width)"
        )
        XCTAssertGreaterThanOrEqual(
            copyFrame.height,
            24,
            "Inline error Copy hit target height must be at least 24pt, got \(copyFrame.height)"
        )
        try s.press(errorDismiss, "Dismiss inline error")
    }

    func testJobsDetailAndInsightsExposeSemanticHeadings() throws {
        let s = try start()
        try selectRole(s, key: "fx:alpha:1", title: "Platform Engineer")

        let jobHeading = try s.element("Platform Engineer AXHeading") {
            $0.isHeading && $0.headingText == "Platform Engineer"
        }
        if let level = jobHeading.headingLevel {
            XCTAssertEqual(level, 1, "Job detail title heading must be level 1")
        }

        let sectionHeadings = s.elements {
            $0.isHeading && $0.headingText != "Platform Engineer"
        }
        XCTAssertFalse(sectionHeadings.isEmpty, "Job detail must expose AXHeading elements for its section cards")

        try showInsights(s)

        let skillsHeading = try s.element("Skills to build AXHeading") {
            $0.isHeading && $0.headingText == "Skills to build"
        }
        if let level = skillsHeading.headingLevel {
            XCTAssertEqual(level, 3, "Insights card heading should be level 3")
        }
    }

    func testResumeStudioAndRedraftSheetExposeSemanticHeadings() throws {
        let s = try startStudio()

        let sectionHeading = try s.element("Projects section AXHeading") {
            $0.isHeading && $0.headingText == "Projects"
        }
        if let level = sectionHeading.headingLevel {
            XCTAssertEqual(level, 2, "Resume outline section heading should be level 2")
        }

        let entryHeading = try s.element("ML Engineer entry AXHeading") {
            $0.isHeading && $0.headingText == "ML Engineer"
        }
        if let level = entryHeading.headingLevel {
            XCTAssertEqual(level, 3, "Resume outline entry heading should be level 3")
        }

        try s.openRedraft()
        try s.waitForState("Redraft sheet open") { $0.isRedraftOpen }

        let redraftTitle = try s.element("Redraft sheet AXHeading") {
            $0.isHeading && $0.headingText == "Redraft v3"
        }
        if let level = redraftTitle.headingLevel {
            XCTAssertEqual(level, 1, "Modal sheet title heading must be level 1")
        }

        let scopeHeading = try s.element("What to re-pick AXHeading") {
            $0.isHeading && $0.headingText == "What to re-pick"
        }
        if let level = scopeHeading.headingLevel {
            XCTAssertEqual(level, 2, "Redraft form section heading should be level 2")
        }

        try s.closeRedraft()
    }

    func testResumeStudioIconControlsExpose28ptHitTargets() throws {
        let s = try startStudio()

        let controls: [(String, (AX) -> Bool)] = [
            ("Resume Studio Refresh button", { $0.role == kAXButtonRole && $0.identifier == "studio.refresh" }),
            ("Override ML Engineer disclosure button", { $0.role == kAXButtonRole && $0.identifier == "studio.overrides.job1" }),
            ("Move Projects section up button", { $0.role == kAXButtonRole && $0.accessibleName == "Move Projects section up" }),
            ("Move Projects section down button", { $0.role == kAXButtonRole && $0.accessibleName == "Move Projects section down" }),
            ("Move ML Engineer up button", { $0.role == kAXButtonRole && $0.accessibleName == "Move ML Engineer up" }),
            ("Move ML Engineer down button", { $0.role == kAXButtonRole && $0.accessibleName == "Move ML Engineer down" }),
            ("Remove ML Engineer button", { $0.role == kAXButtonRole && $0.accessibleName == "Remove ML Engineer" }),
        ]

        for (description, predicate) in controls {
            let element = try s.element(description, predicate)
            let frame = try XCTUnwrap(element.frame, "\(description) must expose an AX frame")
            XCTAssertGreaterThanOrEqual(
                frame.width,
                28,
                "\(description) hit target width must be at least 28pt, got \(frame.width)"
            )
            XCTAssertGreaterThanOrEqual(
                frame.height,
                28,
                "\(description) hit target height must be at least 28pt, got \(frame.height)"
            )
        }
    }
}
