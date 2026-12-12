import AppKit
import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers
import XCTest
import os
@testable import VaniApply

@MainActor
final class CompanyLogoImagesTests: XCTestCase {
    private final class CollectedImages {
        var items: [NSImage?] = []
    }

    nonisolated override func setUp() async throws {
        try await super.setUp()
        await MainActor.run { CompanyLogoImages.reset() }
    }

    nonisolated override func tearDown() async throws {
        await MainActor.run { CompanyLogoImages.reset() }
        try await super.tearDown()
    }

    private func tempDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("vani-logo-tests-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    private func makePNGData(width: Int = 32, height: Int = 32) throws -> Data {
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            throw NSError(domain: "CompanyLogoImagesTests", code: 1)
        }
        ctx.setFillColor(CGColor(red: 0.2, green: 0.5, blue: 0.8, alpha: 1.0))
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        guard let cgImage = ctx.makeImage() else {
            throw NSError(domain: "CompanyLogoImagesTests", code: 2)
        }
        let mutable = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(
            mutable as CFMutableData,
            UTType.png.identifier as CFString,
            1,
            nil
        ) else {
            throw NSError(domain: "CompanyLogoImagesTests", code: 3)
        }
        CGImageDestinationAddImage(dest, cgImage, nil)
        guard CGImageDestinationFinalize(dest) else {
            throw NSError(domain: "CompanyLogoImagesTests", code: 4)
        }
        return mutable as Data
    }

    private func writePNG(in dir: URL, name: String, data: Data? = nil) throws -> String {
        let png = try data ?? makePNGData()
        let url = dir.appendingPathComponent(name)
        try png.write(to: url)
        return url.path
    }

    // MARK: - Unit Tests

    func testCacheMissLookupIsNonBlockingAndDoesNotDecode() throws {
        let dir = try tempDir()
        let path = try writePNG(in: dir, name: "acme.png")
        let calls = OSAllocatedUnfairLock(initialState: 0)
        CompanyLogoImages.reset { p in
            calls.withLock { $0 += 1 }
            return CompanyLogoImages.decodeCGImage(at: p)
        }

        if case .uncached = CompanyLogoImages.cachedImage(for: path) {
            // Expected
        } else {
            XCTFail("Expected .uncached for a path that has not been loaded yet")
        }
        XCTAssertEqual(calls.withLock { $0 }, 0, "cachedImage(for:) must never trigger synchronous disk decode")
        XCTAssertEqual(CompanyLogoImages.count, 0)
    }

    func testLoadDecodesOffMainActorAndCachesHit() async throws {
        let dir = try tempDir()
        let path = try writePNG(in: dir, name: "stripe.png")
        let state = OSAllocatedUnfairLock(initialState: (calls: 0, ranOnMainThread: true))
        CompanyLogoImages.reset { p in
            let isMain = Thread.isMainThread
            state.withLock {
                $0.calls += 1
                $0.ranOnMainThread = isMain
            }
            return CompanyLogoImages.decodeCGImage(at: p)
        }

        let loadedResult = await CompanyLogoImages.load(path)

        let loaded = try XCTUnwrap(loadedResult)
        XCTAssertTrue(loaded.isValid)
        XCTAssertEqual(loaded.size.width, 32)
        XCTAssertEqual(loaded.size.height, 32)
        let observed = state.withLock { $0 }
        XCTAssertEqual(observed.calls, 1)
        XCTAssertFalse(observed.ranOnMainThread, "Logo disk read and decode must run off the main actor")

        switch CompanyLogoImages.cachedImage(for: path) {
        case .hit(let cached):
            XCTAssertTrue(cached === loaded)
        case .missing, .uncached:
            XCTFail("Expected .hit after load completes")
        }

        let secondResult = await CompanyLogoImages.load(path)

        let second = try XCTUnwrap(secondResult)
        XCTAssertTrue(second === loaded)
        XCTAssertEqual(state.withLock { $0.calls }, 1, "Second load must hit cache without decoding again")
    }

    func testConcurrentLoadsForSamePathDeduplicate() async throws {
        let dir = try tempDir()
        let path = try writePNG(in: dir, name: "linear.png")
        let calls = OSAllocatedUnfairLock(initialState: 0)
        CompanyLogoImages.reset { p in
            calls.withLock { $0 += 1 }
            Thread.sleep(forTimeInterval: 0.05)
            return CompanyLogoImages.decodeCGImage(at: p)
        }

        let collected = CollectedImages()
        let tasks = (0..<16).map { _ in
            Task { @MainActor in
                let image = await CompanyLogoImages.load(path)
                collected.items.append(image)
            }
        }
        for task in tasks { await task.value }
        let results = try collected.items.map { try XCTUnwrap($0) }
        XCTAssertEqual(results.count, 16)

        XCTAssertEqual(calls.withLock { $0 }, 1, "Concurrent requests for the same path must deduplicate")
        let first = try XCTUnwrap(results.first)
        for image in results {
            XCTAssertTrue(image === first, "All deduplicated callers should receive the same NSImage instance")
        }
    }

    func testNegativeCachingForMissingAndInvalidFiles() async throws {
        let dir = try tempDir()
        let missingPath = dir.appendingPathComponent("does-not-exist.png").path
        let invalidURL = dir.appendingPathComponent("corrupt.png")
        try Data("not a valid png".utf8).write(to: invalidURL)
        let invalidPath = invalidURL.path

        let calls = OSAllocatedUnfairLock(initialState: [String: Int]())
        CompanyLogoImages.reset { p in
            calls.withLock { $0[p, default: 0] += 1 }
            return CompanyLogoImages.decodeCGImage(at: p)
        }

        for path in [missingPath, invalidPath] {
            if case .uncached = CompanyLogoImages.cachedImage(for: path) {
                // Expected
            } else {
                XCTFail("Expected .uncached before initial load for \(path)")
            }

            let first = await CompanyLogoImages.load(path)
            XCTAssertNil(first)
            XCTAssertEqual(calls.withLock { $0[path] }, 1)

            if case .missing = CompanyLogoImages.cachedImage(for: path) {
                // Expected
            } else {
                XCTFail("Expected .missing negative cache entry for \(path)")
            }

            let second = await CompanyLogoImages.load(path)
            XCTAssertNil(second)
            XCTAssertEqual(calls.withLock { $0[path] }, 1, "Negative cache must prevent repeated disk reads")
        }
    }

    func testLRUEvictionEvictsOnlyLeastRecentlyUsedEntry() async throws {
        let dir = try tempDir()
        let png = try makePNGData()
        let p1 = try writePNG(in: dir, name: "1.png", data: png)
        let p2 = try writePNG(in: dir, name: "2.png", data: png)
        let p3 = try writePNG(in: dir, name: "3.png", data: png)
        let p4 = try writePNG(in: dir, name: "4.png", data: png)

        CompanyLogoImages.reset(maxEntries: 3)

        let p1Result = await CompanyLogoImages.load(p1)

        _ = try XCTUnwrap(p1Result)
        let p2Result = await CompanyLogoImages.load(p2)
        _ = try XCTUnwrap(p2Result)
        let p3Result = await CompanyLogoImages.load(p3)
        _ = try XCTUnwrap(p3Result)
        XCTAssertEqual(CompanyLogoImages.count, 3)

        // Touch p1 so p2 becomes the least-recently-used entry.
        if case .hit = CompanyLogoImages.cachedImage(for: p1) {
            // Expected
        } else {
            XCTFail("Expected p1 to be cached")
        }

        // Loading p4 should evict only p2, keeping p1, p3, and p4.
        let p4Result = await CompanyLogoImages.load(p4)
        _ = try XCTUnwrap(p4Result)
        XCTAssertEqual(CompanyLogoImages.count, 3)

        if case .uncached = CompanyLogoImages.cachedImage(for: p2) {
            // Expected
        } else {
            XCTFail("Expected least-recently-used entry p2 to be evicted")
        }
        for retained in [p1, p3, p4] {
            if case .hit = CompanyLogoImages.cachedImage(for: retained) {
                // Expected
            } else {
                XCTFail("Expected \(retained) to remain cached after single-entry LRU eviction")
            }
        }
    }

    func testDefaultMaxEntriesCoversThousandRowPage() {
        XCTAssertEqual(CompanyLogoImages.defaultMaxEntries, 1024)
        XCTAssertEqual(CompanyLogoImages.maxEntries, 1024)
    }

    // MARK: - Performance Benchmark

    func testMainThreadTimeFor1000RowsAcrossOver512UniqueLogos() async throws {
        let dir = try tempDir()
        let png = try makePNGData(width: 64, height: 64)
        let uniqueCount = 600
        let paths: [String] = try (0..<uniqueCount).map { i in
            try writePNG(in: dir, name: "logo-\(i).png", data: png)
        }
        let rows: [String] = (0..<1000).map { paths[$0 % uniqueCount] }

        // Baseline: previous synchronous @MainActor NSImage(contentsOf:) with 512-entry removeAll() flush.
        let baselineStart = ContinuousClock.now
        var legacyCache: [String: NSImage?] = [:]
        var legacyHits = 0
        for path in rows {
            if let hit = legacyCache[path] {
                if hit != nil { legacyHits += 1 }
                continue
            }
            var image = NSImage(contentsOf: URL(fileURLWithPath: path))
            if let i = image, !i.isValid || i.size.width <= 0 || i.size.height <= 0 { image = nil }
            if legacyCache.count >= 512 { legacyCache.removeAll() }
            legacyCache[path] = image
            if image != nil { legacyHits += 1 }
        }
        let baselineDuration = baselineStart.duration(to: .now)
        XCTAssertEqual(legacyHits, 1000)

        // After (cold): synchronous main-thread lookup during initial 1,000-row pass never blocks on disk I/O.
        CompanyLogoImages.reset()
        let coldStart = ContinuousClock.now
        var coldUncached = 0
        for path in rows {
            if case .uncached = CompanyLogoImages.cachedImage(for: path) {
                coldUncached += 1
            }
        }
        let coldDuration = coldStart.duration(to: .now)
        XCTAssertEqual(coldUncached, 1000)

        // Populate cache asynchronously off @MainActor across all 600 unique files.
        let loads = paths.map { path in
            Task { @MainActor in
                _ = await CompanyLogoImages.load(path)
            }
        }
        for load in loads { await load.value }
        XCTAssertEqual(CompanyLogoImages.count, uniqueCount, "All 600 unique logos must fit without thrashing")

        // After (warm): synchronous main-thread lookup for all 1,000 rows hits in O(1) without eviction.
        let warmStart = ContinuousClock.now
        var warmHits = 0
        for path in rows {
            if case .hit = CompanyLogoImages.cachedImage(for: path) {
                warmHits += 1
            }
        }
        let warmDuration = warmStart.duration(to: .now)
        XCTAssertEqual(warmHits, 1000)

        XCTAssertLessThan(
            coldDuration,
            baselineDuration,
            "Cold main-thread lookup (\(coldDuration)) should be faster than synchronous baseline (\(baselineDuration))"
        )
        XCTAssertLessThan(
            warmDuration,
            baselineDuration,
            "Warm main-thread lookup (\(warmDuration)) should be faster than synchronous baseline (\(baselineDuration))"
        )
    }
}
