// The app as a person uses it, against the mock world: what can break between the pieces.
import { act, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { request } from "./api/client";
import type { Item, Subscription, WatchFront } from "./api/gen/api";
import { published } from "./lib/format";
import { FakeEventSource, openApp } from "./test-app";

const DEPOT = "https://www.youtube.com/watch?v=MOCK-new";
async function preview(url: string, scenario: "normal" | "empty" = "normal") {
  const app = openApp(`/add?url=${encodeURIComponent(url)}`, scenario);
  await app.user.click(await screen.findByRole("button", { name: "Look it up" }));
  return app;
}
const rowWith = async (text: string) => (await screen.findAllByText(text))[0]?.closest("li") as HTMLElement;

describe("the door", () => {
  it("makes the account on first run and opens the app", async () => {
    const { user } = openApp("/", "first-run");
    await user.type(await screen.findByLabelText("Name"), "sam");
    await user.type(screen.getByLabelText("Password"), "a long one");
    await user.click(screen.getByRole("button", { name: "Create the account" }));
    expect(await screen.findByText(/Nothing here yet/)).toBeDefined();
  });

  it("says how to make the first account when dlish was opened by a public name", async () => {
    const { user, world } = openApp("/", "first-run");
    await user.type(await screen.findByLabelText("Name"), "sam");
    await user.type(screen.getByLabelText("Password"), "a long one");
    const message =
      "Open dlish once by its address, such as http://192.168.1.10:8425, and make the account there.";
    const refusal = Response.json({ error: { code: "FORBIDDEN", message } }, { status: 403 });
    vi.spyOn(world, "handle").mockResolvedValueOnce(refusal);
    await user.click(screen.getByRole("button", { name: "Create the account" }));
    expect((await screen.findByRole("alert")).textContent).toBe(message);
  });

  it("says why a sign-in failed, then lets the right password in to the page asked for", async () => {
    const { user } = openApp("/settings", "signed-out");
    await user.type(await screen.findByLabelText("Name"), "sam");
    await user.type(screen.getByLabelText("Password"), "wrong");
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect((await screen.findByRole("alert")).textContent).toBe("That name and password do not match.");
    await user.clear(screen.getByLabelText("Password"));
    await user.type(screen.getByLabelText("Password"), "password{Enter}");
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeDefined();
  });

  it("goes back to the sign-in page when the session ends", async () => {
    const { user, world } = openApp("/");
    await screen.findByText("Downloading now");
    await world.handle(new Request("http://mock/api/v1/session", { method: "DELETE" }));
    await user.click(screen.getByRole("link", { name: "Settings" }));
    expect(await screen.findByRole("button", { name: "Sign in" })).toBeDefined();
  });
});

describe("adding", () => {
  it("shows where a video goes and why, then downloads it", async () => {
    const { user } = await preview(DEPOT);
    expect(await screen.findByText(/Rule 2 matched: the channel is Night Bus Sessions/)).toBeDefined();
    expect(await screen.findByText(/Season 2026/)).toBeDefined();
    // Enter accepts the preview.
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Download"));
    await user.keyboard("{Enter}");
    expect(await screen.findByText("Downloading now")).toBeDefined();
  });

  it("previews another library without a second lookup, and puts the new rule before the old one", async () => {
    const { user, world, requests } = await preview(DEPOT);
    await user.click(await screen.findByRole("radio", { name: "Kids" }));
    expect(await screen.findByText("/media/kids/")).toBeDefined();
    expect(requests.filter((request) => request.endsWith("/lookup"))).toHaveLength(1);
    await user.click(screen.getByRole("checkbox", { name: /Always send Night Bus Sessions to Kids/ }));
    await user.click(screen.getByRole("button", { name: "Download" }));
    expect(await screen.findByText("Added, and the new rule is saved.")).toBeDefined();
    const answer = await world.handle(new Request("http://mock/api/v1/rules"));
    const { data } = (await answer.json()) as {
      data: { library_id: number; match: { channels?: { id: string }[] } }[];
    };
    expect(data[1]).toMatchObject({ library_id: 1, match: { channels: [{ id: "UC-nightbussessions" }] } });
    expect(data[2]).toMatchObject({ library_id: 2 });
  });

  it("does not offer a video that is already here", async () => {
    await preview("https://www.youtube.com/watch?v=MOCK-soup");
    expect(await screen.findByText("You already have this")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
  });

  it("subscribes to a playlist, with the count on the button", async () => {
    const { user, router } = await preview("https://www.youtube.com/playlist?list=PLMOCK");
    // 26 are listed. Two are here, and three wait or run.
    const button = await screen.findByRole("button", { name: /^Subscribe and download \d+$/ });
    expect(button.textContent).toBe("Subscribe and download 21");
    expect(screen.getByText(/You have 2 already\. 3 already in the queue\./)).toBeDefined();
    await user.click(screen.getByRole("radio", { name: "Concerts" }));
    expect(await screen.findByText("Your choice, for all of its videos.")).toBeDefined();
    await user.click(button);
    expect(await screen.findByRole("heading", { name: "River stories" })).toBeDefined();
    expect(router.state.location.pathname).toBe("/subscriptions");
    expect((screen.getByLabelText("Library for new videos") as HTMLSelectElement).value).toBe("2");
  });

  it("downloads only the ticked videos of a list, once", async () => {
    const { user, router, requests } = await preview("https://www.youtube.com/playlist?list=PLMOCK");
    await user.click(await screen.findByRole("radio", { name: /^Download once/ }));
    await user.click(screen.getByRole("radio", { name: "The ones I tick below" }));
    const button = await screen.findByRole("button", { name: "Download" });
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(true));
    const have = screen.getByRole("checkbox", { name: /^Bean learns to wave ?You have this/ });
    expect((have as HTMLInputElement).disabled).toBe(true);
    await user.click(screen.getByRole("checkbox", { name: /^Bean learns to wave \(part 2\)/ }));
    await user.click(screen.getByRole("button", { name: "Show more" }));
    await waitFor(() => expect(screen.getAllByRole("checkbox")).toHaveLength(26));
    await user.click(await screen.findByRole("button", { name: "Download 1" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/"));
    expect(requests.filter((sent) => sent.includes("/shows"))).toHaveLength(1);
  });

  it("leaves out what a subscription skips, but nothing of a single download", async () => {
    const { user } = await preview("https://www.youtube.com/@otterandbean", "empty");
    expect((await screen.findByRole("checkbox", { name: "Shorts" })).matches(":checked")).toBe(true);
    await user.click(screen.getByRole("radio", { name: /^Everything there is/ }));
    await screen.findByRole("button", { name: /^Subscribe and download \d+$/ });
    await user.type(screen.getByLabelText(/Titles with these words/), "part");
    expect(await screen.findByText(/\d+ videos skipped\./)).toBeDefined();
    await user.click(screen.getByRole("radio", { name: /^Download once/ }));
    expect(screen.queryByRole("checkbox", { name: "Shorts" })).toBeNull();
    await waitFor(() => expect(screen.queryByText(/videos skipped\./)).toBeNull());
  });

  it("offers only new videos when subscribing to a channel", async () => {
    const { user } = await preview("https://www.youtube.com/@kettle", "empty");
    expect(await screen.findByText(/Nothing downloads today/)).toBeDefined();
    expect(screen.getByRole("button", { name: "Subscribe" })).toBeDefined();
    await user.click(screen.getByRole("radio", { name: /^Download once/ }));
    expect(await screen.findByRole("button", { name: "Download 10" })).toBeDefined();
    const amount = screen.getByLabelText("How many of the newest");
    await user.clear(amount);
    await user.type(amount, "3");
    expect(await screen.findByRole("button", { name: "Download 3" })).toBeDefined();
  });

  it("does not offer an old count while the new one is on its way", async () => {
    const { user, world } = await preview("https://www.youtube.com/@kettle", "empty");
    await user.click(await screen.findByRole("radio", { name: /^Download once/ }));
    const button = await screen.findByRole("button", { name: "Download 10" });
    const answer = world.handle.bind(world);
    let release = () => {};
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    vi.spyOn(world, "handle").mockImplementation(async (sent) => {
      if (sent.url.endsWith("/preview")) await slow;
      return answer(sent);
    });
    await user.click(screen.getByRole("radio", { name: /^Everything there is/ }));
    expect((button as HTMLButtonElement).disabled).toBe(true);
    release();
    const fresh = await screen.findByRole("button", { name: "Download 26" });
    await waitFor(() => expect((fresh as HTMLButtonElement).disabled).toBe(false));
  });

  it("says what an empty playlist means before subscribing to it", async () => {
    const { user } = await preview("https://www.youtube.com/playlist?list=EMPTY", "empty");
    expect(await screen.findByText("The site listed no videos yet.")).toBeDefined();
    await user.click(screen.getByRole("radio", { name: "New videos only" }));
    expect(await screen.findByText(/first check that finds any counts as already seen/)).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Subscribe" }));
    expect(await screen.findByText(/^Subscribed to .* The site listed no videos yet\.$/)).toBeDefined();
  });

  it("moves a pasted video to the front when it waits with a whole playlist", async () => {
    const { user, router } = await preview("https://www.youtube.com/playlist?list=PLMOCK", "empty");
    await user.click(await screen.findByRole("button", { name: "Subscribe and download 26" }));
    await screen.findByRole("heading", { name: "River stories" });
    await router.navigate({ to: "/add", state: { lookup: "https://www.youtube.com/watch?v=MOCK-wave" } });
    await user.click(await screen.findByRole("button", { name: "Download it next" }));
    expect(await screen.findByText("Moved to the front of the queue.")).toBeDefined();
  });

  it("explains a refused link, with yt-dlp's words folded away", async () => {
    await preview("https://intranet.example/q3?fail=unsupported");
    expect(await screen.findByRole("heading", { name: "No video found at that link" })).toBeDefined();
    expect(screen.getByText(/Unsupported URL/).closest("details")?.open).toBe(false);
  });

  it("takes cookies for a link that needs them, then looks again", async () => {
    const { user, router } = await preview("https://www.youtube.com/watch?v=MOCK-tram&fail=needs_login");
    await user.click(await screen.findByRole("link", { name: "Add cookies" }));
    const input = await screen.findByLabelText("Add cookies.txt");
    await user.upload(input, new File(["not cookies"], "cookies.txt", { type: "text/plain" }));
    expect((await screen.findByRole("alert")).textContent).toContain("not a cookies.txt file");
    await user.upload(
      input,
      new File([".youtube.com\tTRUE\t/\tTRUE\t0\ta\tb"], "cookies.txt", { type: "text/plain" }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/add"));
  });

  it("refuses text that is not a link, and takes a link pasted anywhere on Home", async () => {
    const { user, router } = openApp("/");
    const box = await screen.findByLabelText("Link to a video, playlist or channel");
    await user.type(box, "not a link{Enter}");
    expect((await screen.findByText(/That is not a link/)).role).toBe("alert");
    act(() => (document.activeElement as HTMLElement).blur());
    await user.paste(DEPOT);
    expect(await screen.findByText("Full set at the Eastgate depot")).toBeDefined();
    expect(router.state.location.href).toBe("/add");
  });
});

describe("trouble", () => {
  it("shows a sentence for every failure, and retries or skips on request", async () => {
    const { user } = openApp("/", "failures");
    const unknown = await rowWith("A very quiet sneeze");
    await user.click(within(unknown).getByRole("button", { name: /Try again/ }));
    await waitFor(() => expect(screen.queryByText("A very quiet sneeze")).toBeNull());
    const gone = await rowWith("A loaf for people with no time");
    expect(gone.textContent).toContain("Trying again will not help.");
    await user.click(within(gone).getByRole("button", { name: /Dismiss/ }));
    await waitFor(() => expect(screen.queryByText("A loaf for people with no time")).toBeNull());
    expect((await rowWith("Tuning a flea-market plane")).querySelector("button")).toBeNull();
  });

  it("runs a stuck video again once its site has cookies, without asking twice", async () => {
    const { user, requests } = openApp("/");
    const tram = await rowWith("Last tram, whole route");
    await user.click(within(tram).getByRole("link", { name: /Add cookies/ }));
    const file = new File([".youtube.com\tTRUE\t/\tTRUE\t0\ta\tb"], "cookies.txt", { type: "text/plain" });
    await user.upload(await screen.findByLabelText("Add cookies.txt"), file);
    expect(await screen.findByText("Downloading now")).toBeDefined();
    await waitFor(() => expect(screen.queryByText("Last tram, whole route")).toBeNull());
    // The server retries by itself. A second request could meet a job that is already running.
    expect(requests.filter((request) => request.endsWith("/retry"))).toHaveLength(0);
  });

  it("makes one notice of six failures with one cause, and fixes them together", async () => {
    const { user, requests } = openApp("/", "stale");
    await user.click(await screen.findByRole("button", { name: "Update and retry 6" }));
    await waitFor(() => expect(screen.queryByText(/yt-dlp needs an update/)).toBeNull(), { timeout: 4000 });
    expect(requests.filter((request) => request.endsWith("/retry"))).toHaveLength(6);
  });

  it("makes one notice of a site that wants a sign-in, and tries all of it again", async () => {
    const { user, requests } = openApp("/", "sign-in");
    const notice = (await screen.findByRole("heading", { name: "YouTube wants you signed in" })).closest(
      '[role="alert"]',
    ) as HTMLElement;
    expect(notice.textContent).toContain("It refused 3 videos. 57 more of the same channel or playlist wait");
    expect(screen.queryByRole("heading", { name: "Needs you" })).toBeNull();
    await user.click(within(notice).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(screen.queryByText("YouTube wants you signed in")).toBeNull());
    expect(requests.filter((request) => request.endsWith("/retry"))).toEqual([
      "POST /api/v1/sites/youtube.com/retry",
    ]);
  });

  it("says why downloads for a library that is away are waiting", async () => {
    openApp("/", "unmounted");
    const title = await screen.findByRole("heading", { name: /for Concerts (is|are) waiting$/ });
    expect(title.closest('[role="alert"]')?.textContent).toContain("disk may not be mounted");
  });

  it("says so when the server fails", async () => {
    openApp("/", "broken");
    expect((await screen.findAllByText("dlish could not read its database.")).length).toBeGreaterThan(0);
  });
});

describe("live updates", () => {
  it("moves a download along, and announces only its end", async () => {
    const { world } = openApp("/");
    expect(await screen.findByText("62%")).toBeDefined();
    act(() => world.tick());
    expect(await screen.findByText("63%")).toBeDefined();
    const log = screen.getByRole("log");
    const before = log.textContent;
    act(() => world.tick());
    expect(log.textContent).toBe(before);
    act(() => {
      for (let step = 0; step < 28; step++) world.tick();
    });
    // The next download starts in the same moment, and must not hide this.
    await waitFor(() => expect(within(log).getByText("Dovetails by hand, no jig has arrived")).toBeDefined());
  });

  it("connects again after being refused, and says so meanwhile", async () => {
    openApp("/");
    await screen.findByText("Downloading now");
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      FakeEventSource.all[0]?.refuse();
      expect(screen.getByText("Reconnecting")).toBeDefined();
      await act(() => vi.advanceTimersByTimeAsync(1100));
      expect(FakeEventSource.all).toHaveLength(2);
      await waitFor(() => expect(screen.queryByText("Reconnecting")).toBeNull());
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("rules", () => {
  const verdicts = async () => {
    const region = await screen.findByRole("region", { name: "Rules" });
    // The first list holds the rules. The folders under "Lands at" are a list too.
    return [...(within(region).getAllByRole("list")[0]?.children ?? [])].map((row) => row.textContent ?? "");
  };

  it("tests a recent video at once and shows what every rule says", async () => {
    openApp("/libraries");
    await waitFor(async () =>
      expect((await verdicts())[1]).toContain("Fits: the channel is Night Bus Sessions"),
    );
    const rows = await verdicts();
    expect(rows[0]).toContain("No. The channel is Night Bus Sessions.");
    expect(rows[2]).toContain("Not reached.");
    expect(rows[4]).toContain("Everything else");
  });

  it("moves a rule, keeps the focus on it, and tests again without another lookup", async () => {
    const { user, requests } = openApp("/libraries");
    await waitFor(async () => expect((await verdicts())[1]).toContain("Fits"));
    await user.click(screen.getByRole("button", { name: "Move rule 2 up" }));
    await waitFor(async () =>
      expect((await verdicts())[0]).toContain("Fits: the channel is Night Bus Sessions"),
    );
    await waitFor(async () => expect((await verdicts())[1]).toContain("Not reached."));
    // It is first now, so only the way down is left.
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Move rule 1 down");
    expect(requests.filter((request) => request.endsWith("/lookup"))).toHaveLength(1);
  });

  it("puts the rules back when the server refuses the new order", async () => {
    const { user, world } = openApp("/libraries");
    await waitFor(async () => expect((await verdicts())[1]).toContain("Fits"));
    await world.handle(new Request("http://mock/api/v1/rules/4", { method: "DELETE" }));
    await user.click(screen.getByRole("button", { name: "Move rule 2 up" }));
    expect(await screen.findByText(/The rules changed somewhere else/)).toBeDefined();
    await waitFor(async () => expect(await verdicts()).toHaveLength(4));
    expect((await verdicts())[0]).toContain("Otter & Bean");
  });

  it("writes a new rule from typed names and from the tested video", async () => {
    const { user } = openApp("/libraries");
    await waitFor(async () => expect((await verdicts())[1]).toContain("Fits"));
    await user.click(screen.getByRole("button", { name: "Add a rule" }));
    const form = screen.getByRole("form", { name: "New rule" });
    await user.click(within(form).getByRole("button", { name: "Save rule" }));
    expect(within(form).getByRole("alert").textContent).toContain("Fill in");
    await user.click(within(form).getByRole("button", { name: "Add Night Bus Sessions" }));
    await user.type(within(form).getByLabelText("Or another"), "Salt, Fat & Co");
    await user.click(within(form).getByRole("button", { name: "Add “and”" }));
    await user.selectOptions(
      within(form).getAllByLabelText("What to look at")[1] as HTMLElement,
      "it is shorter than",
    );
    await user.type(within(form).getByLabelText("Length in minutes"), "3");
    await user.selectOptions(within(form).getByLabelText("Library"), "Live");
    await user.click(within(form).getByRole("button", { name: "Save rule" }));
    await waitFor(async () =>
      expect((await verdicts())[4]).toContain(
        "If the channel is Night Bus Sessions or Salt, Fat & Co and it is shorter than 3 min",
      ),
    );
  });

  it("edits and deletes a rule", async () => {
    const { user } = openApp("/libraries");
    await user.click(await screen.findByRole("button", { name: "Edit rule 1" }));
    await user.click(screen.getByRole("button", { name: "Remove Kettle Physics" }));
    await user.click(screen.getByRole("button", { name: "Save rule" }));
    await waitFor(async () => expect((await verdicts())[0]).toMatch(/^1If the channel is Otter & BeanKids/));
    await user.click(screen.getByRole("button", { name: "Edit rule 1" }));
    await user.click(screen.getByRole("button", { name: "Delete rule" }));
    await waitFor(async () => expect(await verdicts()).toHaveLength(4));
  });
});

describe("subscriptions", () => {
  it("pauses, checks and ends one, and says why a check failed", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("link", { name: /Kettle Physics/ }));
    expect(await screen.findByText("The last check failed.")).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Check now" }));
    await waitFor(() => expect(screen.queryByText("The last check failed.")).toBeNull());
    await user.click(screen.getByRole("button", { name: "Pause" }));
    expect(await screen.findByRole("button", { name: "Resume" })).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Unsubscribe, keep the videos" }));
    await waitFor(() => expect(screen.queryByRole("link", { name: /Kettle Physics/ })).toBeNull());
    expect(screen.getByRole("link", { name: /Otter & Bean/ })).toBeDefined();
  });

  it("says that one waits for a sign-in, and what it leaves out", async () => {
    const { user } = openApp("/subscriptions", "sign-in");
    expect(await screen.findByText("YouTube wants you signed in.")).toBeDefined();
    expect(screen.getByText(/3 videos left out, for paying members only/)).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(screen.queryByText("YouTube wants you signed in.")).toBeNull());
  });

  it("skips by the title, and says so in its sentence", async () => {
    const { user } = openApp("/subscriptions");
    expect(
      await screen.findByText("Keep everything, but skip Shorts and members-only videos."),
    ).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Change what it keeps" }));
    await user.click(screen.getByRole("checkbox", { name: "Shorts" }));
    await user.type(screen.getByLabelText(/Titles with these words/), "trailer, sneak peek,");
    await user.type(screen.getByLabelText(/Longer than/), "90");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(
      await screen.findByText(
        "Keep everything, but skip members-only videos, titles with “trailer” or “sneak peek” and videos longer than 90 minutes.",
      ),
    ).toBeDefined();
    // Another change must not undo this one.
    await user.click(screen.getByRole("button", { name: "Pause" }));
    expect(await screen.findByRole("button", { name: "Resume" })).toBeDefined();
    expect(screen.getByText(/titles with “trailer”/)).toBeDefined();
  });

  it("says how many videos a limit deletes, and deletes none before the answer", async () => {
    const { user, requests } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    await user.type(screen.getByLabelText(/Only the newest/), "1");
    await user.click(screen.getByRole("checkbox", { name: "Also delete videos that nobody has watched" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    const agree = await screen.findByRole("button", { name: /^Delete \d+ videos? and save$/ });
    expect(document.activeElement?.textContent).toBe("Go back");
    await user.click(screen.getByRole("button", { name: "Go back" }));
    expect(agree.isConnected).toBe(false);
    expect(requests.some((request) => request.startsWith("PUT"))).toBe(false);
    await user.click(screen.getByRole("button", { name: "Save" }));
    await user.click(await screen.findByRole("button", { name: /and save$/ }));
    expect(await screen.findByText(/^Keep only the newest video, watched or not, but skip/)).toBeDefined();
  });

  /** Notes what is saved, and lets a test hold back the answer to a preview. */
  function watchSaves() {
    const saved: unknown[] = [];
    const answers: (() => void)[] = [];
    const send = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (init?.method === "PUT") saved.push(JSON.parse(String(init.body)));
      const answer = send(input, init);
      if (input.endsWith("/keep-preview")) await new Promise<void>((resolve) => answers.push(resolve));
      return answer;
    });
    return { saved, answers };
  }

  it("saves only the limit that was counted, however late the count comes", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    const { saved, answers } = watchSaves();
    const last = screen.getByLabelText(/Only the newest/);
    await user.type(last, "1");
    await user.click(screen.getByRole("checkbox", { name: "Also delete videos that nobody has watched" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(answers).toHaveLength(1));
    await user.type(last, "0"); // which makes it 10
    await act(async () => answers[0]?.());
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false),
    );
    expect(screen.queryByRole("button", { name: /and save$/ })).toBeNull();
    expect(saved).toEqual([]);

    await user.clear(last);
    await user.type(last, "2");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(answers).toHaveLength(2));
    await act(async () => answers[1]?.());
    const agree = screen.queryByRole("button", { name: /and save$/ });
    if (agree) await user.click(agree);
    await screen.findByText(/^Keep only the newest 2 videos/);
    expect(saved).toEqual([{ keep: { keep_last: 2, delete_unwatched: true }, agreed: expect.any(Array) }]);
  });

  it("does not save a limit that was changed while an empty count was on its way", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    const { saved, answers } = watchSaves();
    const last = screen.getByLabelText(/Only the newest/);
    await user.type(last, "500");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(answers).toHaveLength(1));
    await user.clear(last);
    await act(async () => answers[0]?.());
    await waitFor(() =>
      expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false),
    );
    expect(saved).toEqual([]);
  });

  it("tells the new number if more would go than was agreed to", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    const [show] = await request<Subscription[]>("GET", "/subscriptions");
    const { latest } = await request<Subscription>("GET", `/subscriptions/${show?.id}`);
    const rest = latest.filter((item) => item.state === "have").slice(1);
    expect(rest).toHaveLength(1);
    const mark = (watched: boolean) =>
      request("PUT", "/watch/watched", { item_ids: rest.map((item) => item.id), watched });
    await mark(false);
    const { answers } = watchSaves();
    await user.type(screen.getByLabelText(/Only the newest/), "1");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(answers).toHaveLength(1));
    await mark(true); // after the server counted none, someone finishes watching it
    await act(async () => answers[0]?.());
    expect(await screen.findByText(/videos that you have not agreed to/)).toBeDefined();
    await user.click(await screen.findByRole("button", { name: "Delete 1 video and save" }));
    expect(await screen.findByText(/^Keep only the newest video/)).toBeDefined();
  });

  it("sends only what was changed", async () => {
    const { user } = openApp("/subscriptions");
    const pause = await screen.findByRole("button", { name: "Pause" });
    const { saved } = watchSaves();
    await user.click(pause);
    await user.click(await screen.findByRole("button", { name: "Resume" }));
    await screen.findByRole("button", { name: "Pause" });
    await user.click(screen.getByRole("button", { name: "Change what it keeps" }));
    await user.click(screen.getByRole("checkbox", { name: "Shorts" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("button", { name: "Change what it keeps" });
    expect(saved).toEqual([
      { paused: true },
      { paused: false },
      { skip: expect.objectContaining({ shorts: false, members_only: true }) },
    ]);
  });

  it("names the videos that a limit deletes, the newest first", async () => {
    const { user } = openApp("/subscriptions");
    const [show] = await request<Subscription[]>("GET", "/subscriptions");
    const { latest } = await request<Subscription>("GET", `/subscriptions/${show?.id}`);
    const [, ...rest] = latest.filter((item) => item.state === "have");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    await user.type(screen.getByLabelText(/Only the newest/), "1");
    await user.click(screen.getByRole("checkbox", { name: "Also delete videos that nobody has watched" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    const list = await screen.findByRole("region", { name: "Videos that go" });
    const lines = within(list).getAllByRole("listitem");
    expect(rest.length).toBeGreaterThan(0);
    expect(lines).toHaveLength(rest.length);
    rest.forEach((item, i) => {
      expect(lines[i]?.textContent).toContain(item.media.title);
      expect(lines[i]?.textContent).toContain(published(item.media.published_at ?? ""));
    });
  });

  it("says that a limit deletes nothing because the order is unknown", async () => {
    const { user, world } = openApp("/subscriptions");
    world.isUnordered = true;
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    await user.type(screen.getByLabelText(/Only the newest/), "1");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("This deletes nothing now.")).toBeDefined();
    expect(screen.getByText(/cannot tell whether they are among the newest/)).toBeDefined();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByText(/^Keep only the newest video/);
    expect(screen.getByText(/cannot tell whether they are among the newest/)).toBeDefined();
  });

  it("asks before going on deletes what became too much during a pause", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Pause" }));
    const resume = await screen.findByRole("button", { name: "Resume" });
    const [show] = await request<Subscription[]>("GET", "/subscriptions");
    const { latest } = await request<Subscription>("GET", `/subscriptions/${show?.id}`);
    const doomed = latest.filter((item) => item.state === "have").slice(1);
    await request("PUT", `/subscriptions/${show?.id}`, {
      keep: { keep_last: 1, delete_unwatched: true },
      agreed: doomed.map((item) => item.id),
    });
    const { saved } = watchSaves();
    await user.click(resume);
    expect(await screen.findByRole("region", { name: "Videos that go" })).toBeDefined();
    expect(document.activeElement?.textContent).toBe("Stay paused");
    await user.click(screen.getByRole("button", { name: "Stay paused" }));
    await user.click(await screen.findByRole("button", { name: "Resume" }));
    await user.click(await screen.findByRole("button", { name: /^Delete \d+ videos? and resume$/ }));
    expect(await screen.findByRole("button", { name: "Pause" })).toBeDefined();
    expect(saved.at(-1)).toEqual({ paused: false, agreed: doomed.map((item) => item.id) });
  });

  it("says how many videos it leaves out, and why", async () => {
    openApp("/subscriptions");
    expect(await screen.findByText(/^2 videos left out, because you skip members-only ones\./)).toBeDefined();
    expect(screen.getByText(/^14 videos left out, of the kinds/)).toBeDefined();
  });

  it("deletes only what was watched unless told otherwise", async () => {
    const { user } = openApp("/subscriptions");
    await user.click(await screen.findByRole("button", { name: "Change what it keeps" }));
    await user.type(screen.getByLabelText(/Only the newest/), "1");
    await user.click(screen.getByRole("button", { name: "Save" }));
    // One of the two was watched, so it may go.
    await screen.findByRole("button", { name: "Delete 1 video and save" });
    await user.click(screen.getByRole("button", { name: "Go back" }));
    const { newest } = await request<WatchFront>("GET", "/watch");
    await request("PUT", "/watch/watched", { item_ids: newest.map((card) => card.item_id), watched: false });
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText(/^Keep only the newest video, and any not watched yet/)).toBeDefined();
  });

  it("says how to get the first one", async () => {
    openApp("/subscriptions", "empty");
    expect(await screen.findByText("You have no subscriptions yet")).toBeDefined();
  });
});

describe("the rest", () => {
  it("opens a video as a sheet over the page", async () => {
    const { user, router } = openApp("/");
    await user.click(
      (await screen.findAllByRole("link", { name: "Soup from the back of the fridge" }))[0] as HTMLElement,
    );
    const sheet = await screen.findByRole("dialog", { name: "Soup from the back of the fridge" });
    expect(await within(sheet).findByText(/\/media\/channels\/Low Boil Kitchen.*\.mkv$/)).toBeDefined();
    await user.click(within(sheet).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(router.state.location.pathname).toBe("/");
  });

  it("deletes a video only after asking", async () => {
    const { user, requests } = openApp("/");
    await user.click(
      (await screen.findAllByRole("link", { name: "Soup from the back of the fridge" }))[0] as HTMLElement,
    );
    const sheet = await screen.findByRole("dialog");
    await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Keep it"));
    expect(within(sheet).getByText("These go:")).toBeDefined();
    expect(within(sheet).queryByText(/^These stay/)).toBeNull();
    await user.click(within(sheet).getByRole("button", { name: "Keep it" }));
    expect(requests.some((request) => request.startsWith("DELETE"))).toBe(false);
    await user.click(within(sheet).getByRole("button", { name: "Delete the video" }));
    await user.click(await within(sheet).findByRole("button", { name: "Delete" }));
    expect(await within(sheet).findByText(/^This was deleted\./)).toBeDefined();
    expect(within(sheet).getByRole("link", { name: "Download again" })).toBeDefined();
  });

  it("gets subtitles for a video that is on disk", async () => {
    const { user, world, requests } = openApp("/?item=102");
    const sheet = await screen.findByRole("dialog");
    await user.click(await within(sheet).findByRole("button", { name: "Get subtitles" }));
    const form = await within(sheet).findByRole("form", { name: "Get subtitles" });
    const languages = within(form).getByLabelText<HTMLInputElement>("Languages");
    expect(languages.value).toBe("en");
    expect(document.activeElement).toBe(languages);
    expect(within(form).getByText(/they contain mistakes/)).toBeDefined();
    expect(within(form).getByLabelText<HTMLInputElement>("Machine-made ones will do").checked).toBe(false);
    await user.click(within(form).getByRole("button", { name: "Get subtitles" }));
    expect(await within(sheet).findByText("In the queue for subtitles")).toBeDefined();
    expect(requests).toContain("POST /api/v1/items/102/subtitles");
    // It can be watched and deleted all the while.
    expect(within(sheet).getByRole("link", { name: "Watch" })).toBeDefined();
    expect(within(sheet).getByRole("button", { name: "Delete the video" })).toBeDefined();
    const read = () => request<Item>("GET", "/items/102");
    for (let i = 0; i < 200 && (await read()).job; i++) act(() => world.tick());
    expect(await within(sheet).findByText(/\.en\.srt$/)).toBeDefined();
    expect(screen.queryByText(`${(await read()).media.title} has arrived`)).toBeNull();
  });

  it("says that a site had no subtitles, and lets a person ask again", async () => {
    const { user, world } = openApp("/?item=102");
    const sheet = await screen.findByRole("dialog");
    act(() => world.setSpeechless(102, { no_subtitles: ["en"], lost_subtitles: ["fr", "de"] }));
    expect(
      await within(sheet).findByText("The site had no subtitles in en when dlish last asked."),
    ).toBeDefined();
    expect(within(sheet).getByText(/^Subtitles in fr, de did not come\./)).toBeDefined();
    await user.click(await within(sheet).findByRole("button", { name: "Get subtitles" }));
    expect(await within(sheet).findByLabelText("Languages")).toBeDefined();
    await user.click(within(sheet).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Get subtitles"));
  });

  it("gets the missing subtitles of a library", async () => {
    const { user, requests } = openApp("/libraries");
    const opener = (await screen.findAllByRole("button", { name: "Get missing subtitles", hidden: true }))[0];
    await user.click(opener as HTMLElement);
    const form = await screen.findByRole("form", { name: "Get subtitles", hidden: true });
    await user.click(within(form).getByRole("button", { name: "Get subtitles", hidden: true }));
    expect(await screen.findByText(/^(dlish looks for subtitles for|Nothing )/)).toBeDefined();
    expect(requests.some((sent) => /^POST \/api\/v1\/libraries\/\d+\/subtitles$/.test(sent))).toBe(true);
  });

  it("names the files that stay, before the answer", async () => {
    const { user, world } = openApp("/?item=102");
    const sheet = await screen.findByRole("dialog");
    const files = (await request<Item>("GET", "/items/102")).files;
    const changed = files[0]?.path ?? "";
    const name = changed.split("/").pop() ?? "";
    world.changed.add(changed);
    await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
    const stays = await within(sheet).findByText(/^These stay, because dlish did not write them/);
    expect(name).not.toBe("");
    expect(stays.parentElement?.textContent).toContain(name);
    const goes = within(sheet).queryByText("These go:")?.parentElement?.textContent ?? "";
    expect(goes).not.toContain(name);
  });

  it("does not offer to delete files that are not there", async () => {
    const { user, world } = openApp("/?item=102");
    const sheet = await screen.findByRole("dialog");
    for (const file of (await request<Item>("GET", "/items/102")).files) world.moved.add(file.path);
    await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
    expect(await within(sheet).findByText(/^None of this video’s files are where/)).toBeDefined();
    expect(within(sheet).queryByRole("button", { name: "Delete" })).toBeNull();
    await user.click(within(sheet).getByRole("button", { name: "Take it off the list" }));
    expect(await within(sheet).findByText(/^The file is no longer where dlish put it/)).toBeDefined();
    expect(within(sheet).queryByRole("link", { name: "Watch" })).toBeNull();
  });

  it("says why it cannot delete a video whose files all changed", async () => {
    const { user, world } = openApp("/?item=102");
    const sheet = await screen.findByRole("dialog");
    for (const file of (await request<Item>("GET", "/items/102")).files) world.changed.add(file.path);
    await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
    expect(await within(sheet).findByText("dlish cannot delete this video.")).toBeDefined();
    expect(within(sheet).queryByRole("button", { name: "Delete" })).toBeNull();
    expect(within(sheet).queryByRole("button", { name: "Take it off the list" })).toBeNull();
  });

  it("keeps saying that files could not be deleted yet", async () => {
    const { user, world } = openApp("/?item=102");
    world.isStuck = true;
    const sheet = await screen.findByRole("dialog");
    await user.click(await within(sheet).findByRole("button", { name: "Delete the video" }));
    await user.click(await within(sheet).findByRole("button", { name: "Delete" }));
    expect(await within(sheet).findByText("Its files could not all be deleted yet.")).toBeDefined();
  });

  it("shows why the last library cannot go, and changes nothing", async () => {
    const { user } = openApp("/libraries");
    const form = await screen.findByRole("form", { name: "Kids", hidden: true });
    await user.click(within(form).getByRole("button", { name: /Remove library/, hidden: true }));
    expect((await within(form).findByRole("alert", { hidden: true })).textContent).toContain(
      "A rule still files videos here",
    );
  });

  it("saves a setting without losing the others", async () => {
    const { user, world } = openApp("/settings");
    await user.selectOptions(await screen.findByLabelText("At the same time"), "5 downloads");
    await user.click(screen.getByRole("checkbox", { name: /Update by itself/ }));
    await user.type(screen.getByLabelText(/Private networks/), "192.168.1.20/32");
    await user.click(screen.getByRole("button", { name: "Save networks" }));
    await waitFor(async () => {
      const answer = await world.handle(new Request("http://mock/api/v1/settings"));
      expect(((await answer.json()) as { data: unknown }).data).toEqual({
        ytdlp_channel: "nightly",
        auto_update: false,
        max_downloads: 5,
        allowed_lan: ["192.168.1.20/32"],
      });
    });
  });
});
