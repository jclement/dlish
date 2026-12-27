import { describe, expect, it } from "vitest";
import type { Home, Item } from "./gen/api";
import { noteItem, placeItem, withMissedItems } from "./home";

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
  ...part,
});
const ids = (state: Home) =>
  Object.fromEntries(Object.entries(state).map(([list, items]) => [list, items.map((i: Item) => i.id)]));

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
});

it("does not let a slow load undo news that overtook it", async () => {
  let answer: (home: Home) => void = () => {};
  const load = withMissedItems(() => new Promise((resolve) => (answer = resolve)));
  noteItem(item(1, "have"));
  answer(home({ downloading: [item(1, "wanted", "running")] }));
  expect(ids(await load)).toEqual({ needs_you: [], downloading: [], waiting: [], arrived: [1] });
});
