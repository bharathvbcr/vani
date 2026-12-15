import Foundation

// Which requests may wait for which. The Safari appex receives its messages one at a time, so a
// handler that answers each one before taking the next makes a bank read wait behind any op that
// goes to the agent (a `vani jobs find` can hold the hop for its whole 5 s). NativeLanes gives each
// kind of work a serial lane of its own:
//
//   store    the bank, the resume/cover files and everything else that answered inline before: opening
//            Preview (resumeOpen, resumeOpenData, coverOpen), draft (rare, asked for by the owner, and in
//            Safari answered at once), unknown or malformed requests. Run inside submit,
//            on one serial queue, so they keep the order they arrived in (put, patch, get, an open
//            beside a delete) and are answered before submit returns, on submit's thread, exactly as
//            when the handler ran them inline.
//   telemetry fire-and-forget activity logs (`log`) and fill reports (`fillReport`). Runs asynchronously
//            on its own serial queue so telemetry appends and log rotations never stall interactive `.store`
//            requests (`get`, `put`, `patch`).
//   lookup   jobFind and jobMark. One lane, one at a time: each runs `vani jobs` (about 1.5 GB) in the
//            agent, and this lane is what keeps page scans from starting several at once.
//   jobs     jobStart and jobResult: a hop to the agent's job table, which answers at once.
//   similar  Fill's meaning check, `vani answers similar` in the agent (up to 9 s).
//   ingest   jobsIngest, `vani jobs ingest` (up to 35 s). Its own lane: behind it a jobMark would
//            outlive the extension's 10 s, and in front of it nothing it waits for is shared.
//   contacts `vani contacts` short ops (get/put/list/import, up to 8 s host / 13 s XPC).
//            Its own async lane with a 15 s wait limit so short lookups never sit behind 45 s choose calls.
//   contactsChoose `vani contacts` choose ops (up to 45 s host / 50 s XPC).
//            Its own async lane so slow `choose` calls never block `.store` or short `.contacts` ops.
//
// Every lane except store runs on its own serial queue; its reply is handed to `replyQueue` when one
// is given (the appex's main queue, where Safari's requests have always been completed), else sent
// from the lane's queue. Each lane holds a
// bounded number of requests (running plus waiting); one more is answered at once with code "busy"
// and never runs. A request that waited in its lane past the extension's own deadline for it is
// answered "busy" instead of run: its caller has gone, and running it would still start a `vani`.
// Every request gets exactly one reply.
public final class NativeLanes: @unchecked Sendable {
    public enum Lane: String, CaseIterable, Sendable {
        case store, telemetry, lookup, jobs, similar, ingest, contacts, contactsChoose
    }

    /// The lane of a request. Anything that is not an object with a known op (malformed, unknown, an op
    /// this side does not have) is answered from the request alone, so it goes to the store lane.
    public static func lane(for request: Any) -> Lane {
        guard let obj = request as? [String: Any], let op = obj["op"] as? String else { return .store }
        switch op {
        case "log", "fillReport": return .telemetry
        case "jobFind", "jobMark": return .lookup
        case "jobStart", "jobResult": return .jobs
        case "similar": return .similar
        case "jobsIngest": return .ingest
        case "contacts":
            let sub = (obj["request"] as? [String: Any])?["op"] as? String
            return sub == "choose" ? .contactsChoose : .contacts
        default: return .store
        }
    }

    /// Requests a lane holds, running plus waiting. A request past these is refused at once; one that
    /// waited past maxWaits is refused when its turn comes, so a cap only has to cover a burst.
    ///   telemetry      64: matches the port queue bound (nativeport.ts maxQueued) so a 10-report burst and
    ///                  concurrent activity logs queue without stalling `.store`.
    ///   lookup         4: a page and its frames each ask once (content.ts asks one at a time per frame), and
    ///                  a find is about 1 s; under load a hop takes up to 5 s and the 10 s wait refuses the rest.
    ///   jobs           16: the hop is milliseconds once the agent is up (10 s cold); a "busy" poll is asked
    ///                  again with backoff (suggestjob.ts TRANSIENT_POLL), and this lane refuses only a runaway.
    ///   similar        2: 10 s against up to 9 s, but 1 to 4 s is usual; a refusal reads as "did not run".
    ///   ingest         2: a crawl sends one batch at a time and waits for it.
    ///   contacts       16: a Fill asks several known keys; refuses only a runaway.
    ///   contactsChoose 16: a Fill asks up to 8 choose calls; refuses only a runaway.
    ///   store          64: the extension's own bound on calls pending on one port (nativeport.ts maxQueued).
    public static let defaultLimits: [Lane: Int] = [
        .store: 64, .telemetry: 64, .lookup: 4, .jobs: 16, .similar: 2, .ingest: 2, .contacts: 16, .contactsChoose: 16,
    ]

    /// How long a request may wait in its lane before it starts: bounded by the extension's deadline
    /// for each op (store.ts CALL_TIMEOUT_MS: telemetry 5 s; background.ts NATIVE_OP_BUDGET_MS: lookup 10 s,
    /// jobs 4 s queue wait + 10 s XPC < 15 s, similar 10 s, ingest 40 s, contacts short 15 s, contacts choose 45 s).
    /// The store lane runs inline and never waits in a queue of its own.
    public static let defaultMaxWaits: [Lane: TimeInterval] = [
        .telemetry: 5, .lookup: 10, .jobs: 4, .similar: 10, .ingest: 40, .contacts: 15, .contactsChoose: 45,
    ]

    private final class Queue: @unchecked Sendable {
        let queue: DispatchQueue
        let limit: Int
        let maxWait: TimeInterval?
        private let lock = NSLock()
        private var held = 0

        init(_ lane: Lane, limit: Int, maxWait: TimeInterval?) {
            queue = DispatchQueue(label: "dev.vbcr.vani.apply.lane.\(lane.rawValue)")
            self.limit = max(1, limit)
            self.maxWait = maxWait
        }

        func admit() -> Bool {
            lock.withLock {
                guard held < limit else { return false }
                held += 1
                return true
            }
        }

        func leave() { lock.withLock { held -= 1 } }
    }

    /// A request crossing to its lane's queue. The message is the Foundation objects Safari decoded
    /// (or a test built) and nothing writes to it after submit, so reading it on another thread is safe.
    private struct Carried: @unchecked Sendable {
        let request: Any
    }

    /// A reply crossing from a lane's queue to `replyQueue`. Built on the lane's queue and only read after.
    private struct Answer: @unchecked Sendable {
        let reply: [String: Any]
    }

    /// Asynchronous Preview launcher used when `prepare` returns `.deferredOpen`. Invokes its
    /// completion callback with `true` if Preview opened the URL, or `false` on error.
    public typealias AsyncOpen = @Sendable (URL, @escaping @Sendable (Bool) -> Void) -> Void

    /// Ensures a deferred async reply is delivered at most once, hopping to `replyQueue` when set.
    private final class OnceReply: @unchecked Sendable {
        private let lock = NSLock()
        private var sent = false
        private let replyQueue: DispatchQueue?
        private let reply: @Sendable ([String: Any]) -> Void

        init(replyQueue: DispatchQueue?, reply: @escaping @Sendable ([String: Any]) -> Void) {
            self.replyQueue = replyQueue
            self.reply = reply
        }

        func send(_ payload: [String: Any]) {
            let shouldSend = lock.withLock { () -> Bool in
                guard !sent else { return false }
                sent = true
                return true
            }
            guard shouldSend else { return }
            let answer = Answer(reply: payload)
            let deliver: @Sendable () -> Void = { self.reply(answer.reply) }
            if let replyQueue { replyQueue.async(execute: deliver) } else { deliver() }
        }
    }

    private let queues: [Lane: Queue]
    private let prepare: @Sendable (Any) -> NativeProtocol.HandleOutcome
    private let asyncOpen: AsyncOpen?
    private let replyQueue: DispatchQueue?

    /// `handle` answers one request synchronously (e.g. `NativeProtocol.handle`). It is called for a
    /// store request on the store queue and for any other on its lane's queue, never for a refused one.
    /// `limits` and `maxWaits` replace the defaults lane by lane. `replyQueue` is where a reply from a lane
    /// other than store is delivered, always with async: no lane queue ever waits on it, so a caller that
    /// waits on the store lane from that queue cannot deadlock with it.
    public convenience init(limits: [Lane: Int] = [:], maxWaits: [Lane: TimeInterval] = [:], replyQueue: DispatchQueue? = nil,
                            handle: @escaping @Sendable (Any) -> [String: Any]) {
        self.init(limits: limits, maxWaits: maxWaits, replyQueue: replyQueue, openResume: nil) { request in
            .reply(handle(request))
        }
    }

    /// `prepare` answers one request with `NativeProtocol.HandleOutcome`. When `.deferredOpen` is
    /// returned on `.store`, the store lane releases immediately after the file lookup and temp copy
    /// finish, and `openResume` runs asynchronously with its single reply delivered on `replyQueue`.
    public init(limits: [Lane: Int] = [:], maxWaits: [Lane: TimeInterval] = [:], replyQueue: DispatchQueue? = nil,
                openResume: AsyncOpen?,
                prepare: @escaping @Sendable (Any) -> NativeProtocol.HandleOutcome) {
        var queues: [Lane: Queue] = [:]
        for lane in Lane.allCases {
            queues[lane] = Queue(lane, limit: limits[lane] ?? Self.defaultLimits[lane] ?? 1,
                                 maxWait: maxWaits[lane] ?? Self.defaultMaxWaits[lane])
        }
        self.queues = queues
        self.prepare = prepare
        self.asyncOpen = openResume
        self.replyQueue = replyQueue
    }

    /// The reply to a request its lane had no room for.
    public static func busy(_ lane: Lane, limit: Int) -> [String: Any] {
        ["error": "Vani Apply is busy: \(limit) earlier \(lane.rawValue) request(s) are still being answered; try again",
         "code": "busy"]
    }

    /// The reply to a request that waited in its lane past the extension's deadline for it.
    public static func stale(_ lane: Lane, waited: TimeInterval) -> [String: Any] {
        ["error": "Vani Apply was busy: this \(lane.rawValue) request waited \(Int(waited.rounded())) s and did not run; try again",
         "code": "busy"]
    }

    /// Answer `request` through `reply`, exactly once. A store request and a refused one are answered on the
    /// caller's thread before this returns; any other is answered later on `replyQueue` (or its lane's queue).
    public func submit(_ request: Any, reply: @escaping @Sendable ([String: Any]) -> Void) {
        let lane = Self.lane(for: request)
        guard let q = queues[lane] else { return reply(["error": "no lane for this request"]) }
        guard q.admit() else { return reply(Self.busy(lane, limit: q.limit)) }
        let carried = Carried(request: request)
        let prepare = self.prepare
        let asyncOpen = self.asyncOpen
        let replyQueue = self.replyQueue
        if lane == .store {
            let outcome = q.queue.sync { prepare(carried.request) }
            q.leave()
            switch outcome {
            case .reply(let answer):
                reply(answer)
            case .deferredOpen(let prepared):
                guard let asyncOpen else {
                    reply(prepared.failureReply)
                    return
                }
                let once = OnceReply(replyQueue: replyQueue, reply: reply)
                asyncOpen(prepared.url) { opened in
                    once.send(prepared.reply(opened: opened))
                }
            }
            return
        }
        let admitted = DispatchTime.now().uptimeNanoseconds
        q.queue.async {
            let waited = TimeInterval(DispatchTime.now().uptimeNanoseconds - admitted) / 1e9
            let outcome: NativeProtocol.HandleOutcome
            if let maxWait = q.maxWait, waited > maxWait {
                outcome = .reply(Self.stale(lane, waited: waited))
            } else {
                outcome = prepare(carried.request)
            }
            q.leave()
            switch outcome {
            case .reply(let payload):
                let answer = Answer(reply: payload)
                let send = { reply(answer.reply) }
                if let replyQueue { replyQueue.async(execute: send) } else { send() }
            case .deferredOpen(let prepared):
                let once = OnceReply(replyQueue: replyQueue, reply: reply)
                guard let asyncOpen else {
                    once.send(prepared.failureReply)
                    return
                }
                asyncOpen(prepared.url) { opened in
                    once.send(prepared.reply(opened: opened))
                }
            }
        }
    }
}
