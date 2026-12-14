import Darwin
import Foundation
import Security
import VaniApplyKit

// The Vani Apply agent. launchd starts it on demand when a browser connects to
// its Mach service (the app registers it with SMAppService), and it exits after
// five idle minutes with no job running and no result waiting. It runs the
// `vani` binary bundled beside it with the paths and workspace the app saved,
// and reads the Anthropic key from the login Keychain per job, as the Chrome
// host does. Nothing is logged but job counts.

func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("vani-apply-agent: \(message)\n".utf8))
    exit(1)
}

if CommandLine.arguments.dropFirst().first == "--version" {
    print("vani-apply-agent protocol \(NativeProtocol.version)")
    exit(0)
}

if CommandLine.arguments.dropFirst().first == "--keychain-broker" {
    func writeBrokerReply(_ resp: KeychainBrokerResponse) -> Never {
        if let out = try? JSONEncoder().encode(resp) {
            FileHandle.standardOutput.write(out)
        }
        exit(0)
    }

    // Require the parent process to satisfy the same team code-signing requirement
    // enforced on XPC connections (`AgentConstants.clientRequirement`), so arbitrary
    // local processes cannot invoke this binary to read stored credentials.
    var guest: SecCode?
    var requirement: SecRequirement?
    let attrs: [String: Any] = [kSecGuestAttributePid as String: getppid()]
    guard SecCodeCopyGuestWithAttributes(nil, attrs as CFDictionary, [], &guest) == errSecSuccess,
          let callerCode = guest,
          SecRequirementCreateWithString(AgentConstants.clientRequirement as CFString, [], &requirement) == errSecSuccess,
          let req = requirement,
          SecCodeCheckValidity(callerCode, [], req) == errSecSuccess else {
        writeBrokerReply(KeychainBrokerResponse(ok: false, code: "denied", error: "caller is not signed by team HAUHVD8M37"))
    }

    let input = FileHandle.standardInput.readData(ofLength: KeychainBroker.maxRequestBytes + 1)
    guard input.count <= KeychainBroker.maxRequestBytes else {
        writeBrokerReply(KeychainBrokerResponse(ok: false, code: "invalid", error: "request exceeds limit"))
    }
    guard let outputData = XPCAgentClient().keychainOp(request: input) else {
        writeBrokerReply(KeychainBrokerResponse(ok: false, code: "denied", error: "keychain broker agent unavailable"))
    }
    FileHandle.standardOutput.write(outputData)
    exit(0)
}

let vaniBinary = VaniProcess.helpersDirectory().appendingPathComponent("vani")
let storeDir: URL
do { storeDir = try AppGroup.storeDirectory() } catch { fail("\(error)") }

let jobs = AgentJobs { kind, request in
    // Settings are re-read per job, so a change in the app applies to the next one.
    // An unreadable settings file makes the runner refuse the job with code "settings".
    DraftSettings.runner(loadingFrom: storeDir, vaniBinary: vaniBinary).runJob(kind, input: request)
}

// Sendable by its lock: `last` is read and written only under `lastUse`, and
// AgentJobs is itself lock-guarded.
final class Service: NSObject, AgentXPC, NSXPCListenerDelegate, @unchecked Sendable {
    let jobs: AgentJobs
    let jobsBackends: AgentJobsBackends
    let lastUse = NSLock()
    nonisolated(unsafe) var last = Date()

    init(jobs: AgentJobs, jobsBackends: AgentJobsBackends) {
        self.jobs = jobs
        self.jobsBackends = jobsBackends
    }

    func touch() { lastUse.lock(); last = Date(); lastUse.unlock() }

    func idleSeconds() -> TimeInterval {
        lastUse.lock(); defer { lastUse.unlock() }
        return Date().timeIntervalSince(last)
    }

    func listener(_ listener: NSXPCListener, shouldAcceptNewConnection conn: NSXPCConnection) -> Bool {
        // Only code signed by this team may start jobs: anything else could
        // spend the owner's model budget.
        conn.setCodeSigningRequirement(AgentConstants.clientRequirement)
        conn.exportedInterface = NSXPCInterface(with: AgentXPC.self)
        conn.exportedObject = self
        conn.resume()
        touch()
        return true
    }

    // Every call but `identity` comes from a browser (Safari's appex, or the Chrome host for a
    // draft); the app's own launch-time `identity` call (AppModel.registerAgent) must not make this
    // agent hold serve's gigabyte for its 300 idle seconds, so serve is warmed only by the others.
    func start(kind: String, request: Data, reply: @escaping (String?, String?) -> Void) {
        touch()
        jobsBackends.warm()
        let r = jobs.start(kind: kind, request: request)
        reply(r.id, r.error)
    }

    func result(job: String, reply: @escaping (Data?, Bool, String?) -> Void) {
        touch()
        jobsBackends.warm()
        let r = jobs.result(job: job)
        reply(r.data, r.pending, r.error)
    }

    // Safari's route to the Jobs tab's marks. `vani jobs` reads local files and spends
    // nothing, so these run at once beside a draft. Settings are re-read per call, and a find's or
    // mark's timeout stays under the client's XPC call timeout so a hung vani is an error, not
    // silence. A find goes to this agent's resident `vani jobs serve` (AgentJobsBackends), starting
    // it if no browser request has yet.
    func find(url: String, reply: @escaping (Data?, String?) -> Void) {
        touch()
        let r = jobsBackends.find.find(url: url)
        reply(r.match, r.error)
    }

    func markApplied(key: String, reply: @escaping (String?) -> Void) {
        touch()
        jobsBackends.warm()
        reply(jobsBackends.markApplied.markApplied(key: key))
    }

    // Queueing scraped jobs may drain the inbox into the ledger, so it gets its own ceiling
    // (JobsClient.ingestTimeout), which the client's longer ingest call timeout covers. It runs the
    // command; the next find asks serve to read the ledger first.
    func ingest(payload: Data, reply: @escaping (Data?, String?) -> Void) {
        touch()
        jobsBackends.warm()
        let r = jobsBackends.ingest.ingest(payload: payload)
        reply(r.reply, r.error)
    }

    // Safari's route to Tessl embeddings (`vani answers similar`). It spends nothing and runs at once beside a draft;
    // the request is checked again here (the agent trusts no caller), and vani's deadline is under the client's wait.
    // Settings are re-read per call, as for the Jobs ops. The agent's resident `vani answers serve` answers first, so
    // the model stays loaded between a Fill's checks (SimilarResident.swift; off with the app's similarResident default).
    func similar(request: Data, reply: @escaping (Data?, String?) -> Void) {
        touch()
        jobsBackends.warm()
        let r = SimilarOp.agentReply(request: request,
                                     backend: DraftSettings.similar(loadingFrom: storeDir, vaniBinary: vaniBinary, resident: true))
        reply(r.reply, r.error)
    }

    // Safari's route to Jarvis contacts (`vani contacts`). The payload is validated here (the agent trusts no caller),
    // JarvisLocation is loaded from the store dir per call, and contact values are never logged.
    func contacts(request: Data, reply: @escaping (Data?, String?) -> Void) {
        touch()
        jobsBackends.warm()
        let r = ContactsOp.agentReply(request: request, storeDir: storeDir) {
            DraftSettings.runner(loadingFrom: storeDir, vaniBinary: vaniBinary)
        }
        reply(r.reply, r.error)
    }

    // Lets the app see whose copy of `vani` this agent runs, and take the job back.
    func identity(reply: @escaping (String) -> Void) {
        touch()
        reply(AgentIdentity.bundlePath(helpers: vaniBinary.deletingLastPathComponent()))
    }

    // Signed Data Protection Keychain broker: caller team HAUHVD8M37 is enforced
    // by `listener(_:shouldAcceptNewConnection:)`.
    func keychainOp(request: Data, reply: @escaping (Data?, String?) -> Void) {
        touch()
        reply(KeychainBroker.handle(requestData: request), nil)
    }
}

let jobsBackends = AgentJobsBackends(storeDir: storeDir, vaniBinary: vaniBinary)
let service = Service(jobs: jobs, jobsBackends: jobsBackends)
let listener = NSXPCListener(machServiceName: AgentConstants.machService)
listener.delegate = service
listener.resume()

// exit(0) alone does not end serve: the kernel's closing of this process's end of serve's stdin
// would, but only if no other process held a copy. Serve is asked to exit (stdin closed), waited
// for, then terminated and waited for again, before the agent goes; from then on no serve starts.
// The resident `vani answers serve` is stopped the same way (and killed if it ignores both), and
// each check stops one whose vani binary was replaced.
let idleLimit = 300.0
Thread.detachNewThread { [service] in
    while true {
        Thread.sleep(forTimeInterval: 15)
        SimilarResident.sweepShared()
        if service.idleSeconds() > idleLimit, !service.jobs.hasWork {
            AgentJobsBackends.stopServe()
            SimilarResident.stopShared(exiting: true)
            exit(0)
        }
    }
}
RunLoop.main.run()
