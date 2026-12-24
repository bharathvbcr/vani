import SwiftUI
import VaniApplyKit

/// The one-line hooks a view uses to be driven by a demo. Each takes an id from `DemoCatalog`. In a normal run
/// `DemoRegistry.current` is nil and each adds an inert modifier: nothing is read, observed or drawn, and an entry is
/// not even made. The modifier's type must be the same either way. A view that is conditional content has to be built
/// before a List can count its rows, so an `if` around a row's view made the 5,000-row Jobs list build every row
/// (testAListRowIsNotBuiltToBeCounted).
extension View {
    /// This view is the surface: it is shown for as long as the view is on screen. For panes and sub-views that
    /// something else switches to.
    ///
    ///     HomeView(section: $model.pane).demoSurface("home")
    func demoSurface(_ id: String) -> some View {
        demoMount(id, .surface(.init(isOpen: { true })))
    }

    /// A sheet, popover, dialog or disclosure behind a Bool. Put it beside the presentation, with its binding.
    ///
    ///     .sheet(isPresented: $adding) { AddAnswerSheet() }
    ///     .demoSurface("answers.add", isPresented: $adding)
    func demoSurface(_ id: String, isPresented: Binding<Bool>) -> some View {
        demoMount(id, .surface(.init(
            isOpen: { isPresented.wrappedValue },
            open: { isPresented.wrappedValue = true; return true },
            close: { isPresented.wrappedValue = false })))
    }

    /// A sheet or popover behind an optional item. The closure picks what a demo opens it with; nil means there is
    /// nothing to open it with, and `show` then answers `not_available`.
    ///
    ///     .sheet(item: $editing) { AnswerEditor(answer: $0) }
    ///     .demoSurface("answers.edit", item: $editing) { model.answers.first }
    func demoSurface<Item>(_ id: String, item: Binding<Item?>, _ make: @escaping () -> Item?) -> some View {
        demoMount(id, .surface(.init(
            isOpen: { item.wrappedValue != nil },
            open: { if item.wrappedValue == nil { item.wrappedValue = make() }; return item.wrappedValue != nil },
            close: { item.wrappedValue = nil })))
    }

    /// A picker over a string enum, set by raw value.
    ///
    ///     Picker("Layout", selection: $layoutMode) { … }.demoChoice("jobs.insights.layout", $layoutMode)
    func demoChoice<V>(_ id: String, _ value: Binding<V>) -> some View
        where V: RawRepresentable & CaseIterable, V.RawValue == String {
        demoMount(id, .control(.choice(value)))
    }

    /// A picker whose options depend on the data, each named by the string a demo sets.
    ///
    ///     .demoChoice("studio.version", $version, options: versions.map { ("\($0)", $0) })
    func demoChoice<V: Equatable>(_ id: String, _ value: Binding<V>, options: @autoclosure @escaping () -> [(String, V)]) -> some View {
        demoMount(id, .control(.choice(value, options: options)))
    }

    /// A switch, checkbox or disclosure.
    ///
    ///     Toggle("US first", isOn: $usFirst).demoToggle("pipeline.run.us_first", $usFirst)
    func demoToggle(_ id: String, _ value: Binding<Bool>) -> some View {
        demoMount(id, .control(.toggle(value)))
    }

    /// A text field or editor. `set` can type it out (`typing_ms`).
    ///
    ///     TextField("Question", text: $question).demoText("answers.add.question", $question)
    func demoText(_ id: String, _ value: Binding<String>) -> some View {
        demoMount(id, .control(.text(value)))
    }

    /// A stepper, slider or number field, held to `range`.
    ///
    ///     Stepper("Words", value: $words, in: 40...400).demoNumber("jobs.draft.words", $words, in: 40...400)
    func demoNumber<N: DemoNumber>(_ id: String, _ value: Binding<N>, in range: ClosedRange<Double> = 0...1_000_000) -> some View {
        demoMount(id, .control(.number(value, in: range)))
    }

    /// What a button does. Give it the button's own action, never a copy of its logic.
    ///
    ///     Button("Reload", action: reload).demoAction("jobs.reload", reload)
    ///
    /// `enabled` is the button's own condition, so a demo cannot do what a person could not.
    func demoAction(_ id: String, enabled: Bool = true, _ run: @escaping () -> Void) -> some View {
        demoMount(id, .action(enabled ? run : nil))
    }

    /// A place the spotlight and the pointer can find. A `section` surface is an anchor with its id.
    ///
    ///     LedgerSection(ledger: s.ledger).demoAnchor("pipeline.ledger")
    /// `group` is for one on a Group or Section, which a Form gives to each of its rows: the place is then all of
    /// them. Without it several views with one id are rows of a list, and the newest is the place.
    func demoAnchor(_ id: String, group: Bool = false) -> some View {
        background { if DemoRegistry.current != nil { DemoProbe(id: id, group: group).accessibilityHidden(true) } }
    }

    /// An anchor on something that scrolls. Put it on the ScrollView, List or Form itself.
    ///
    ///     ScrollView { … }.demoRegion("home.content")
    func demoRegion(_ id: String) -> some View { demoAnchor(id) }

    private func demoMount(_ id: String, _ entry: @autoclosure () -> DemoRegistry.Entry) -> some View {
        modifier(DemoMount(id: id, entry: DemoRegistry.current == nil ? nil : entry()))
    }
}

/// What a demo number can be: the two kinds the app's steppers and fields hold.
protocol DemoNumber: Equatable { var demoDouble: Double { get }; init?(demo: Double) }
extension Int: DemoNumber {
    var demoDouble: Double { Double(self) }
    init?(demo: Double) { self.init(exactly: demo) }
}
extension Double: DemoNumber {
    var demoDouble: Double { self }
    init?(demo: Double) { self = demo }
}

extension DemoRegistry.Control {
    @MainActor static func choice<V>(_ value: Binding<V>) -> Self where V: RawRepresentable & CaseIterable, V.RawValue == String {
        choice(value, options: { V.allCases.map { ($0.rawValue, $0) } }, name: { $0.rawValue })
    }

    @MainActor static func choice<V: Equatable>(_ value: Binding<V>, options: @escaping () -> [(String, V)]) -> Self {
        choice(value, options: options, name: { v in options().first { $0.1 == v }?.0 })
    }

    @MainActor private static func choice<V>(_ value: Binding<V>, options: @escaping () -> [(String, V)],
                                             name: @escaping (V) -> String?) -> Self {
        Self(get: { name(value.wrappedValue).map(DemoValue.string) ?? .null },
             set: { v in
                 guard let s = v.string, let picked = options().first(where: { $0.0 == s }) else {
                     throw DemoFailure(.badValue, "use one of: \(options().prefix(40).map(\.0).joined(separator: ", "))")
                 }
                 value.wrappedValue = picked.1
             },
             options: { options().map(\.0) })
    }

    @MainActor static func toggle(_ value: Binding<Bool>) -> Self {
        Self(get: { .bool(value.wrappedValue) }, set: { v in
            guard let b = v.bool else { throw DemoFailure(.badValue, "use true or false") }
            value.wrappedValue = b
        })
    }

    @MainActor static func text(_ value: Binding<String>) -> Self {
        Self(get: { .string(value.wrappedValue) }, set: { v in
            guard let s = v.string else { throw DemoFailure(.badValue, "use a string") }
            value.wrappedValue = s
        })
    }

    @MainActor static func number<N: DemoNumber>(_ value: Binding<N>, in range: ClosedRange<Double>) -> Self {
        Self(get: { .number(value.wrappedValue.demoDouble) }, set: { v in
            guard let d = v.number, range.contains(d), let n = N(demo: d) else {
                throw DemoFailure(.badValue, "use a number from \(range.lowerBound.formatted()) to \(range.upperBound.formatted())")
            }
            value.wrappedValue = n
        })
    }
}

private struct DemoMount: ViewModifier {
    let id: String
    /// Nil outside a demo.
    let entry: DemoRegistry.Entry?
    @State private var token: DemoRegistry.Token?

    func body(content: Content) -> some View {
        // The closures capture this body's values, so a mounted entry is replaced on every pass.
        if let entry, let token { let _ = DemoRegistry.current?.update(id, entry, token) }
        return content
            .onAppear(perform: entry.map { entry in { mount(entry) } })
            .onDisappear(perform: entry == nil ? nil : { token.map { DemoRegistry.current?.unmount($0) } })
    }

    private func mount(_ entry: DemoRegistry.Entry) {
        let t = token ?? DemoRegistry.Token()
        token = t
        DemoRegistry.current?.mount(id, entry, t)
    }
}

private struct DemoProbe: NSViewRepresentable {
    let id: String
    let group: Bool
    func makeNSView(context: Context) -> DemoProbeView {
        let v = DemoProbeView()
        v.id = id
        v.group = group
        return v
    }
    func updateNSView(_ view: DemoProbeView, context: Context) { view.id = id; view.group = group }
}
