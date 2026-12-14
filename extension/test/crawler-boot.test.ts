import { describe, expect, test } from "bun:test";
import { getCrawlerBridge } from "../src/crawler-bridge";
import { getLinkedInDetailReader, isLinkedInJobPage } from "../src/linkedin-host";
import { SENDER_POLICY, checkSender, checkToBackground } from "../src/messages";

describe("on-demand crawler bundle contract", () => {
  test("bootCrawler message shape and page-frame sender policy", () => {
    expect(checkToBackground({ type: "bootCrawler" })).toEqual({ msg: { type: "bootCrawler" } });
    expect(SENDER_POLICY.bootCrawler).toEqual(["topFrame", "subframe"]);

    expect(checkSender({ type: "bootCrawler" }, { kind: "topFrame", tabId: 1, frameId: 0, url: "https://www.linkedin.com/jobs/" })).toBeNull();
    expect(checkSender({ type: "bootCrawler" }, { kind: "subframe", tabId: 1, frameId: 2, url: "https://boards.greenhouse.io/embed/job_board" })).toBeNull();
    expect(checkSender({ type: "bootCrawler" }, { kind: "subframe", tabId: 1, url: "https://boards.greenhouse.io/embed/job_board" })).toMatchObject({ code: "bad_request" });
    expect(checkSender({ type: "bootCrawler" }, { kind: "popup" })).toMatchObject({ code: "bad_request" });
  });

  test("isLinkedInJobPage ignores ordinary LinkedIn pages and matches job pages or SDUI DOM", () => {
    const emptyDoc = { querySelector: () => null } as unknown as Document;
    const sduiDoc = { querySelector: (s: string) => (s.includes("SemanticJobDetails") ? {} : null) } as unknown as Document;
    const jobBoxDoc = { querySelector: (s: string) => (s.includes("job-details") ? {} : null) } as unknown as Document;

    expect(isLinkedInJobPage(emptyDoc, "https://www.linkedin.com/feed/")).toBe(false);
    expect(isLinkedInJobPage(emptyDoc, "https://www.linkedin.com/in/someone/")).toBe(false);
    expect(isLinkedInJobPage(emptyDoc, "https://www.linkedin.com/jobs/view/12345/")).toBe(true);
    expect(isLinkedInJobPage(emptyDoc, "https://www.linkedin.com/jobs/search/?currentJobId=12345")).toBe(true);
    expect(isLinkedInJobPage(emptyDoc, "https://www.linkedin.com/company/acme/?currentJobId=12345")).toBe(true);
    expect(isLinkedInJobPage(jobBoxDoc, "https://www.linkedin.com/company/acme/")).toBe(true);
    expect(isLinkedInJobPage(jobBoxDoc, "https://example.com/careers")).toBe(false);
    expect(isLinkedInJobPage(sduiDoc, "https://example.com/saved.html")).toBe(true);
  });

  test("loading crawler-entry registers both the crawler bridge and the LinkedIn detail reader", async () => {
    await import("../src/crawler-entry");
    const bridge = getCrawlerBridge();
    expect(bridge).not.toBeNull();
    expect(typeof bridge!.scrapeJobs).toBe("function");
    expect(typeof bridge!.crawlToVani).toBe("function");
    expect(typeof bridge!.openScrapedDrawer).toBe("function");
    expect(typeof bridge!.stopCrawl).toBe("function");
    expect(typeof bridge!.isCrawlRunning).toBe("function");
    expect(typeof bridge!.crawlStatus).toBe("function");
    expect(typeof bridge!.attachUi).toBe("function");

    expect(bridge!.isCrawlRunning()).toBe(false);
    expect(bridge!.crawlStatus()).toEqual({ running: false, status: "" });
    expect(bridge!.stopCrawl()).toBe(false);

    // Registering crawler-entry also hooks up LinkedIn detail reading for jobinfo.ts.
    expect(typeof getLinkedInDetailReader()).toBe("function");
  });
});
