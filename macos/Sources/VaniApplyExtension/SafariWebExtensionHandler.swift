import AppKit
import Foundation
import SafariServices
import VaniApplyKit

// Safari's native side of the extension: browser.runtime.sendNativeMessage
// from the extension's background script lands here (content scripts cannot
// reach it). Same protocol and store as the Chrome host. The sandbox cannot
// start `vani`, so the synchronous draft op answers "unsupported"; drafts and
// suggestions go to the Vani Apply agent as jobs over XPC instead, and so do the
// Jobs ops (jobFind/jobMark), which XPCAgentClient answers as a JobsBackend. The similar op
// (Tessl embeddings through `vani answers similar`, SimilarLabels.swift) and contacts op
// (`vani contacts` through Jarvis, Contacts.swift) go the same way: this sandbox starts no
// process, so XPCAgentClient answers them as SimilarBackend and ContactsRunning.
//
// Messages arrive one at a time, so each goes through NativeLanes: a bank op is answered before
// beginRequest returns, on the thread that delivered it, as it always was, and an op that waits on the
// agent is answered later from its own lane, so a bank read never waits behind a Jobs lookup. A late
// reply is completed on the main queue, where every request was completed before.

@objc(SafariWebExtensionHandler)
final class SafariWebExtensionHandler: NSObject, NSExtensionRequestHandling {
    /// One set of lanes per process: Safari may make a new handler for every request, and the lanes
    /// bound only what shares them.
    /// Late replies hop to main with async. Main only ever waits on the store lane, which never waits on
    /// main, so the hop cannot deadlock; a beginRequest delivered on another thread completes a store reply
    /// on that thread and a late one on main, as before.
    private static let lanes = NativeLanes(
        replyQueue: .main,
        openResume: { url, done in
            NSWorkspace.shared.open(url, configuration: NSWorkspace.OpenConfiguration()) { _, error in
                done(error == nil)
            }
        },
        prepare: { message in
            do {
                let agent = XPCAgentClient()
                return NativeProtocol.prepare(message, store: try BankStore.shared(), source: .safari,
                                              agent: agent, jobs: agent, canOpenResume: true,
                                              similar: agent, contacts: agent,
                                              credentials: KeychainCredentialStore(),
                                              diagnosticBundle: agent)
            } catch {
                return .reply(["error": String(describing: error)])
            }
        }
    )

    /// The request's context, held until its one reply. The context is only used to complete the
    /// request, once: inline for a store reply, on the main queue for a late one.
    private struct Pending: @unchecked Sendable {
        let context: NSExtensionContext
    }

    func beginRequest(with context: NSExtensionContext) {
        let item = context.inputItems.first as? NSExtensionItem
        let pending = Pending(context: context)
        guard let message = item?.userInfo?[SFExtensionMessageKey] else {
            return Self.complete(pending, ["error": "no message"])
        }
        Self.lanes.submit(message) { reply in Self.complete(pending, reply) }
    }

    private static func complete(_ pending: Pending, _ reply: [String: Any]) {
        let response = NSExtensionItem()
        response.userInfo = [SFExtensionMessageKey: reply]
        pending.context.completeRequest(returningItems: [response], completionHandler: nil)
    }
}
