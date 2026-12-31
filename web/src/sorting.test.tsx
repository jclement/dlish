import { screen, waitFor, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { openApp } from "./test-app";

it("bookmarks the group and watched switch, and keeps the strips off a filtered page", async () => {
  const { user, router } = openApp("/watch", "many-groups");
  const chips = within(await screen.findByRole("group", { name: "Groups" }));
  expect(chips.getAllByRole("button")).toHaveLength(23);
  await user.click(chips.getByRole("button", { name: /^مشاهدة/ }));
  await user.click(screen.getByRole("button", { name: "Unwatched" }));
  await waitFor(() => expect(router.state.location.search).toMatchObject({ group: 2, watched: "no" }));
  expect(screen.queryByRole("region", { name: "New" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Watched" }));
  await waitFor(() => expect(router.state.location.search).toMatchObject({ watched: "yes" }));
});

it("archives from a card menu, then undoes after the card has gone", async () => {
  const { user } = openApp("/watch?group=none");
  const section = within(await screen.findByRole("region", { name: "Everything" }));
  const more = await section.findByRole("button", { name: "More actions for Otter & Bean" });
  await user.click(more);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Archive" }));
  await waitFor(() => expect(document.contains(more)).toBe(false));
  await user.click(await screen.findByRole("button", { name: "Undo" }));
  expect(await section.findByRole("button", { name: "More actions for Otter & Bean" })).toBeDefined();
});

it("sorts with one key, skips locally and restores the exact card", async () => {
  const { user, requests } = openApp("/watch/sort", "one-group");
  const title = (await screen.findByRole("heading", { level: 2 })).textContent;
  await user.keyboard("1");
  await screen.findByText("Grouped.", { exact: false });
  expect(screen.getByRole("heading", { level: 2 }).textContent).not.toBe(title);
  await user.keyboard("u");
  await waitFor(() => expect(screen.getByRole("heading", { level: 2 }).textContent).toBe(title));
  await user.keyboard("{ArrowRight}");
  await screen.findByText("Skipped.", { exact: false });
  expect(requests.filter((r) => r.includes("PUT /api/v1/watch/sort"))).toHaveLength(2);
  await user.keyboard("a");
  await screen.findByText("Archived.", { exact: false });
  await user.keyboard("w");
  await screen.findByText("Marked as watched.", { exact: false });
  await user.keyboard("n");
  await user.type(await screen.findByLabelText("Group name"), "Weekend walks");
  await user.click(screen.getByRole("button", { name: "Create group" }));
  await screen.findByRole("button", { name: /Weekend walks/ });
});

it("hides archived episodes and filters a show by watched state", async () => {
  const { user, router } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  const episodes = within(await screen.findByRole("region", { name: "Episodes" }));
  const [menu] = episodes.getAllByRole("button", { name: /More actions/ });
  if (!menu) throw new Error("missing episode menu");
  await user.click(menu);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Archive" }));
  await user.click(await screen.findByRole("button", { name: "Show 1 archived" }));
  await waitFor(() => expect(episodes.getAllByRole("link")).toHaveLength(2));
  await user.click(screen.getByRole("button", { name: "Unwatched" }));
  await waitFor(() => expect(router.state.location.search).toMatchObject({ watched: "no", archived: true }));
  expect(episodes.getAllByRole("link")).toHaveLength(1);
});

it("offers the other single from a channel and waits for permission", async () => {
  const { user, requests } = openApp("/watch/sort", "one-group");
  await screen.findByRole("heading", { level: 2 });
  await user.keyboard("s");
  await screen.findByText("Soup from the back of the fridge");
  await user.keyboard("1");
  const more = await screen.findByRole("button", { name: "Also 1 more from Low Boil Kitchen" });
  const changes = () => requests.filter((r) => r.includes("PUT /api/v1/watch/sort")).length;
  expect(changes()).toBe(1);
  await user.click(more);
  await waitFor(() => expect(changes()).toBe(2));
});
