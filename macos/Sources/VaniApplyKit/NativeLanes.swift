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
//   lookup   jobFind and jobMark. One lane, one at a time: each runs `vani jobs` (about 1.5 GB) in the
//            agent, and this lane is what keeps page scans from starting several at once.
//   jobs     jobStart and jobResult: a hop to the agent's job table, which answers at once.
//   similar  Fill's meaning check, `vani answers similar` in the agent (up to 9 s).
//   ingest   jobsIngest, `vani jobs ingest` (up to 35 s). Its own lane: behind it a jobMark would
//            outlive the extension's 10 s, and in front of it nothing it waits for is shared.
//   contacts       short `vani contacts` ops in the agent (get/put/list/import, up to 15 s).
//   contactsChoose slow `vani contacts` `choose` op in the agent (up to 55 s), isolated so slow
//                  model-backed `choose` calls never block short contact lookups or `.store`.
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
        case store, lookup, jobs, similar, ingest, contacts, contactsChoose
    }

    /// The lane of a request. Anything that is not an object with a known op (malformed, unknown, an op
    /// this side does not have) is answered from the request alone, so it goes to the store lane.
    public static func lane(for request: Any) -> Lane {
        guard let dict = request as? [String: Any], let op = dict["op"] as? String else { return .store }
        switch op {
        case "jobFind", "jobMark": return .lookup
        case "jobStart", "jobResult": return .jobs
        case "similar": return .similar
        case "jobsIngest": return .ingest
        case "contacts":
            let innerOp = (dict["request"] as? [String: Any])?["op"] as? String
            return innerOp == "choose" ? .contactsChoose : .contacts
        default: return .store
        }
    }

    /// Requests a lane holds, running plus waiting. A request past these is refused at once; one that
    /// waited past maxWaits is refused when its turn comes, so a cap only has to cover a burst.
    ///   lookup   4: a page and its frames each ask once (content.ts asks one at a time per frame), and
    ///            a find is about 1 s; under load a hop takes up to 5 s and the 10 s wait refuses the rest.
    ///   jobs     16: the hop is milliseconds once the agent is up (10 s cold), and a "busy" poll ends the
    ///            job for the page, so this lane refuses only a runaway.
    ///   similar  2: 10 s against up to 9 s, but 1 to 4 s is usual; a refusal reads as "did not run".
    ///   ingest   2: a crawl sends one batch at a time and waits for it.
    ///   contacts       16: a Fill asks several known keys; refuses only a runaway.
    ///   contactsChoose  8: a Fill makes up to 8 choose calls; isolated from short contact ops.
    ///   store          64: the extension's own bound on calls pending on one port (nativeport.ts maxQueued).
    public static let defaultLimits: [Lane: Int] = [
        .store: 64, .lookup: 4, .jobs: 16, .similar: 2, .ingest: 2, .contacts: 16, .contactsChoose: 8,
    ]

    /// How long a request may wait in its lane before it starts: the extension's deadline for the op
    /// (background.ts: JOB_CALL_MS 10 s for the Jobs and job ops, SIMILAR_MS 10 s, INGEST_CALL_MS 40 s,
    /// contacts short ops 15 s, contacts choose 55 s). The store lane runs inline and never waits in a queue of its own.
    public static let defaultMaxWaits: [Lane: TimeInterval] = [
        .lookup: 10, .jobs: 10, .similar: 10, .ingest: 40, .contacts: 15, .contactsChoose: 55,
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

    private let queues: [Lane: Queue]
    private let handle: @Sendable (Any) -> [String: Any]
    private let replyQueue: DispatchQueue?

    /// `handle` answers one request (NativeProtocol.handle in production). It is called for a store
    /// request on the store queue and for any other on its lane's queue, never for a refused one.
    /// `limits` and `maxWaits` replace the defaults lane by lane. `replyQueue` is where a reply from a lane
    /// other than store is delivered, always with async: no lane queue ever waits on it, so a caller that
    /// waits on the store lane from that queue cannot deadlock with it.
    public init(limits: [Lane: Int] = [:], maxWaits: [Lane: TimeInterval] = [:], replyQueue: DispatchQueue? = nil,
                handle: @escaping @Sendable (Any) -> [String: Any]) {
        var queues: [Lane: Queue] = [:]
        for lane in Lane.allCases {
            queues[lane] = Queue(lane, limit: limits[lane] ?? Self.defaultLimits[lane] ?? 1,
                                 maxWait: maxWaits[lane] ?? Self.defaultMaxWaits[lane])
        }
        self.queues = queues
        self.handle = handle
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

    private static func withReqId(_ reply: [String: Any], _ reqId: String?) -> [String: Any] {
        guard let reqId else { return reply }
        var out = reply
        out["reqId"] = reqId
        return out
    }

    /// Answer `request` through `reply`, exactly once. A store request and a refused one are answered on the
    /// caller's thread before this returns; any other is answered later on `replyQueue` (or its lane's queue).
    public func submit(_ request: Any, reply: @escaping @Sendable ([String: Any]) -> Void) {
        let lane = Self.lane(for: request)
        let dict = request as? [String: Any]
        let reqId = dict.flatMap { NativeProtocol.validatedReqId($0["reqId"]) }
        let reqDeadlineMs = dict.flatMap { NativeProtocol.validatedDeadlineMs($0["deadlineMs"]) }
        guard let q = queues[lane] else { return reply(Self.withReqId(["error": "no lane for this request"], reqId)) }
        guard q.admit() else { return reply(Self.withReqId(Self.busy(lane, limit: q.limit), reqId)) }
        let carried = Carried(request: request)
        let handle = self.handle
        if lane == .store {
            let answer = q.queue.sync { handle(carried.request) }
            q.leave()
            reply(answer)
            return
        }
        let admitted = DispatchTime.now().uptimeNanoseconds
        let replyQueue = self.replyQueue
        q.queue.async {
            let waited = TimeInterval(DispatchTime.now().uptimeNanoseconds - admitted) / 1e9
            let effectiveMaxWait: TimeInterval?
            if let laneMaxWait = q.maxWait, let reqDeadlineMs {
                effectiveMaxWait = min(laneMaxWait, TimeInterval(reqDeadlineMs) / 1000.0)
            } else if let laneMaxWait = q.maxWait {
                effectiveMaxWait = laneMaxWait
            } else if let reqDeadlineMs {
                effectiveMaxWait = TimeInterval(reqDeadlineMs) / 1000.0
            } else {
                effectiveMaxWait = nil
            }
            let answer: Answer
            if let maxWait = effectiveMaxWait, waited > maxWait {
                answer = Answer(reply: Self.withReqId(Self.stale(lane, waited: waited), reqId))
            } else {
                let forwardedRequest: Any
                if let reqDeadlineMs, var forwardedDict = carried.request as? [String: Any] {
                    let remainingMs = max(1, reqDeadlineMs - Int((waited * 1000.0).rounded(.up)))
                    forwardedDict["deadlineMs"] = remainingMs
                    forwardedRequest = forwardedDict
                } else {
                    forwardedRequest = carried.request
                }
                answer = Answer(reply: handle(forwardedRequest))
            }
            q.leave()
            let send = { reply(answer.reply) }
            if let replyQueue { replyQueue.async(execute: send) } else { send() }
        }
    }
}
