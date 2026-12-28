import { describe, expect, it } from "vitest";
import type { Home, Item } from "./gen/api";
import { isRunningLow, noteItem, placeItem, withMissedItems } from "./home";

const item = (id: number, state: string, job?: string) =>
  ({
    id,
    state,
    media: { title: `v${id}` },
    files: [],
    ...(job && { job: { id, state: job } }),
  }) as unknown as Item;

const home = (part: Partial<Home> = {}): Home => ({
  needs_you: [],
  downloading: [],
  waiting: [],
  arrived: [],
  queued_count: 0,
  holds: [],
  ...part,
});
const ids = ({ queued_count: _, holds: __, ...lists }: Home) =>
  Object.fromEntries(Object.entries(lists).map(([list, items]) => [list, items.map((i: Item) => i.id)]));

describe("placeItem", () => {
  it("moves a finished download to the front of Arrived", () => {
    const before = home({
      downloading: [item(1, "wanted", "running"), item(2, "wanted", "running")],
      arrived: [item(9, "have")],
    });
    expect(ids(placeItem(before, item(1, "have")))).toEqual({
      needs_you: [],
      downloading: [2],
      waiting: [],
      arrived: [1, 9],
    });
  });

  it("leaves a video where it is in Arrived while its subtitles are fetched", () => {
    const shown = home({ arrived: [item(9, "have"), item(1, "have")] });
    const during = placeItem(shown, item(1, "have", "running"));
    expect(ids(during)).toMatchObject({ downloading: [1], arrived: [9, 1] });
    expect(ids(placeItem(during, item(1, "have")))).toMatchObject({ downloading: [], arrived: [9, 1] });
    // One that arrived too long ago to be listed does not come back.
    const old = home({ downloading: [item(5, "have", "running")], arrived: [item(9, "have")] });
    expect(ids(placeItem(old, item(5, "have")))).toMatchObject({ downloading: [], arrived: [9] });
  });

  it("drops a members-only video that its subscription mentions", () => {
    const stuck = item(1, "wanted", "needs_user");
    const noted = { ...stuck, job: { ...stuck.job, noted: true } } as Item;
    expect(ids(placeItem(home({ needs_you: [stuck] }), noted)).needs_you).toEqual([]);
  });

  it("keeps an item's place while it only makes progress", () => {
    const before = home({ downloading: [item(1, "wanted", "running"), item(2, "wanted", "running")] });
    expect(ids(placeItem(before, item(1, "wanted", "running"))).downloading).toEqual([1, 2]);
  });

  it("sorts every job state into its list, and drops what Home does not show", () => {
    let state = home();
    for (const [id, job] of [
      [1, "needs_user"],
      [2, "queued"],
      [3, "waiting"],
      [4, "running"],
    ] as const)
      state = placeItem(state, item(id, "wanted", job));
    expect(ids(state)).toEqual({ needs_you: [1], downloading: [4], waiting: [2, 3], arrived: [] });
    expect(ids(placeItem(state, item(1, "ignored"))).needs_you).toEqual([]);
  });

  it("counts a queue that is longer than its list", () => {
    let state = home({ waiting: [item(1, "wanted", "queued")], queued_count: 30 });
    state = placeItem(state, item(1, "wanted", "running"));
    state = placeItem(state, item(1, "wanted", "running"));
    expect(state.queued_count).toBe(29);
    state = placeItem(state, item(20, "wanted", "running")); // one Home had not listed
    expect(state.queued_count).toBe(28);
    state = placeItem(state, item(1, "have"));
    expect(state.queued_count).toBe(28);
    expect(isRunningLow(state)).toBe(true);
    expect(isRunningLow(home({ waiting: [item(1, "wanted", "queued")], queued_count: 1 }))).toBe(false);
  });
});

it("does not let a slow load undo news that overtook it", async () => {
  let answer: (home: Home) => void = () => {};
  const load = withMissedItems(() => new Promise((resolve) => (answer = resolve)));
  noteItem(item(1, "have"));
  answer(home({ downloading: [item(1, "wanted", "running")] }));
  expect(ids(await load)).toEqual({ needs_you: [], downloading: [], waiting: [], arrived: [1] });
});
