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
  await screen.findByText("In Weekend.", { exact: false });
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

it("puts the filters first, counts cards and hides both strips with a single press", async () => {
  const { user } = openApp("/watch", "one-group");
  const groups = await screen.findByRole("group", { name: "Groups" });
  const next = await screen.findByRole("heading", { name: "Continue watching" });
  expect(groups.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  const sort = await screen.findByRole("link", { name: /Sort \d+ videos/ });
  const n = sort.textContent?.match(/\d+/)?.[0];
  expect(within(groups).getByRole("button", { name: /^Not in a group/ }).textContent).toContain(n);
  expect(within(groups).getByRole("button", { name: "Archive" })).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Unwatched" }));
  await waitFor(() => expect(screen.queryByRole("region", { name: "New" })).toBeNull());
  expect(document.contains(next)).toBe(false);
  await user.click(within(groups).getByRole("button", { name: "Weekend" }));
  expect(await screen.findByText("Nothing matches these filters.")).toBeDefined();
  await user.click(within(groups).getByRole("button", { name: "All" }));
  await user.click(
    within(screen.getByRole("group", { name: "Watched status" })).getByRole("button", { name: "All" }),
  );
  await screen.findByRole("heading", { name: "Continue watching" });
});

it("asks before deleting a group and shows the number of cards", async () => {
  const { user, requests } = openApp("/watch", "one-group");
  await user.click(await screen.findByRole("button", { name: "Manage groups" }));
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(await dialog.findByRole("button", { name: "Weekend" }));
  await user.click(dialog.getByRole("button", { name: "Delete group" }));
  expect(requests.some((r) => r.startsWith("DELETE"))).toBe(false);
  expect(dialog.getByText(/0 videos and shows/)).toBeDefined();
  await user.click(dialog.getByRole("button", { name: "Yes, delete group" }));
  await waitFor(() => expect(requests.some((r) => r.startsWith("DELETE"))).toBe(true));
});

it("offers the groups in the card menu and marks the current one", async () => {
  const { user } = openApp("/watch", "one-group");
  const menu = () => within(screen.getByRole("dialog"));
  const open = () =>
    user.click(
      within(screen.getByRole("region", { name: "Everything" })).getByRole("button", {
        name: "More actions for Otter & Bean",
      }),
    );
  await screen.findByRole("button", { name: "More actions for Otter & Bean" });
  await open();
  expect(menu().getByRole("button", { name: "Mark as watched" })).toBeDefined();
  expect(menu().getByRole("button", { name: "New group" })).toBeDefined();
  await user.click(await menu().findByRole("button", { name: "Weekend" }));
  await screen.findByRole("button", { name: "Undo" });
  await open();
  await menu().findByRole("button", { name: "Weekend", pressed: true });
});

it("keeps an archived episode out of a show deletion unless ticked", async () => {
  const { user } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  const episodes = within(await screen.findByRole("region", { name: "Episodes" }));
  const [menu] = episodes.getAllByRole("button", { name: /More actions/ });
  if (!menu) throw new Error("missing episode");
  await user.click(menu);
  await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Archive" }));
  await screen.findByRole("button", { name: "Show 1 archived" });
  await user.click(screen.getByRole("button", { name: "Delete the show and its files" }));
  const choice = await screen.findByRole("checkbox", { name: /Archived/ });
  expect((choice as HTMLInputElement).checked).toBe(false);
});

it("undoes a channel and then the original group choice", async () => {
  const { user } = openApp("/watch/sort", "one-group");
  await screen.findByRole("heading", { level: 2 });
  await user.keyboard("s");
  await screen.findByText("Soup from the back of the fridge");
  await user.keyboard("1");
  await user.click(await screen.findByRole("button", { name: /Also 1 more/ }));
  await waitFor(() => expect(screen.queryByRole("button", { name: /Also 1 more/ })).toBeNull());
  await user.keyboard("u");
  await screen.findByRole("button", { name: /Also 1 more/ });
  await user.keyboard("u");
  await screen.findByText("Soup from the back of the fridge");
});

it("offers Play on an archived show", async () => {
  const { user } = openApp("/watch/show?library=1&key=youtube:channel:UC-otterbean");
  await user.click(await screen.findByRole("button", { name: "Archive" }));
  await screen.findByRole("button", { name: "Bring back" });
  expect(screen.getByRole("link", { name: /^(Play|Go on with) “/ })).toBeDefined();
});

it("explains where the videos went when everything is archived", async () => {
  const { user } = openApp("/watch");
  const everything = within(await screen.findByRole("region", { name: "Everything" }));
  await everything.findByRole("button", { name: "More actions for Otter & Bean" });
  await user.click(everything.getByRole("button", { name: "Select" }));
  const bar = within(await screen.findByRole("region", { name: "Selection" }));
  await user.click(bar.getByRole("button", { name: /^All \d+/ }));
  await user.click(bar.getByRole("button", { name: "Archive" }));
  await screen.findByText("Everything is in the Archive.");
  expect(screen.queryByText(/Nothing has arrived/)).toBeNull();
});
