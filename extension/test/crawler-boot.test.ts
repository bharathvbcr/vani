import { describe, expect, test } from "bun:test";
import { getCrawlerBridge } from "../src/crawler-bridge";
import { getLinkedInDetailReader } from "../src/linkedin-host";
import { SENDER_POLICY, checkSender, checkToBackground } from "../src/messages";

describe("on-demand crawler bundle contract", () => {
  test("bootCrawler message shape and topFrame-only sender policy", () => {
    expect(checkToBackground({ type: "bootCrawler" })).toEqual({ msg: { type: "bootCrawler" } });
    expect(SENDER_POLICY.bootCrawler).toEqual(["topFrame"]);

    expect(checkSender({ type: "bootCrawler" }, { kind: "topFrame", tabId: 1, frameId: 0, url: "https://www.linkedin.com/jobs/" })).toBeNull();
    expect(checkSender({ type: "bootCrawler" }, { kind: "subframe", tabId: 1, frameId: 2, url: "https://www.linkedin.com/jobs/" })).toMatchObject({ code: "bad_request" });
    expect(checkSender({ type: "bootCrawler" }, { kind: "popup" })).toMatchObject({ code: "bad_request" });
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
