import ApplicationServices
import Foundation
import XCTest
import VaniApplyKit

/// AX tree regression checks over the Jobs tab driven in `JobsTabHost`:
/// verifies that icon-only buttons, active filter chips, overflow menus, selection
/// traits, Apply Kit step containers, and Insights chart controls expose clear AX
/// labels, traits, and separate interactive children.
final class AccessibilityRegressionTests: XCTestCase {
    private var session: JobsTabSession?

    override func tearDown() {
        session?.close()
        session = nil
        super.tearDown()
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
}
