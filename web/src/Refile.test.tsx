import { act, screen, waitFor, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { openApp } from "./test-app";

it("asks before moving a show and reports the result", async () => {
  const { user, requests, world } = openApp("/subscriptions?show=117");
  await user.click(await screen.findByRole("button", { name: "Move videos" }));
  const sheet = within(await screen.findByRole("dialog"));
  expect(await sheet.findByText(/other players/i)).toBeDefined();
  await user.selectOptions(sheet.getByLabelText("Move action"), "rules");
  expect(sheet.getByText(/first matching rule/)).toBeDefined();
  expect(sheet.getByText(/downloaded once/i)).toBeDefined();
  expect(sheet.getByText(/Stop finishes/i)).toBeDefined();
  await user.selectOptions(sheet.getByLabelText("Move action"), "another");
  await user.selectOptions(sheet.getByLabelText("Target library"), "2");
  expect(await sheet.findByText(/remove the originals/i)).toBeDefined();
  expect((await sheet.findAllByText(/tvshow.nfo/)).length).toBeGreaterThan(0);
  const yes = await sheet.findByRole("button", { name: "Move" });
  expect(requests).not.toContain("POST /api/v1/moves");
  await waitFor(() => expect((yes as HTMLButtonElement).disabled).toBe(false), { timeout: 2000 });
  await user.click(yes);
  await screen.findByRole("button", { name: "Stop moving" });
  act(() => world.tick());
  await user.click(screen.getByRole("button", { name: "Stop moving" }));
  expect(await screen.findByText(/Moved 1 of/)).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Dismiss move report" }));
  await waitFor(() => expect(screen.queryByText(/Moved 1 of/)).toBeNull());
});

it("replaces a stale Watch preview and waits for a new answer", async () => {
  const { user, world, requests } = openApp("/watch");
  const everything = within(await screen.findByRole("region", { name: "Everything" }));
  await user.click(await everything.findByRole("button", { name: "Select" }));
  await user.click(await screen.findByRole("checkbox", { name: "Otter & Bean" }));
  const handle = world.handle.bind(world);
  world.handle = async (request) => {
    const answer = await handle(request);
    if (!request.url.endsWith("/move-preview")) return answer;
    const { data } = await answer.json();
    data.token = "old";
    data.videos = [{ id: 1, title: "An earlier list", from: "old", to: "new", why: "" }];
    return Response.json({ data });
  };
  await user.click(screen.getByRole("button", { name: "Move" }));
  const sheet = within(await screen.findByRole("dialog"));
  await sheet.findByText("An earlier list");
  await user.selectOptions(sheet.getByLabelText("Move action"), "another");
  expect(sheet.queryByText("An earlier list")).toBeNull();
  await user.selectOptions(sheet.getByLabelText("Target library"), "2");
  const go = await sheet.findByRole("button", { name: "Move" });
  await waitFor(() => expect((go as HTMLButtonElement).disabled).toBe(false), { timeout: 2000 });
  await user.click(go);
  await sheet.findByText(/The list changed/);
  expect(sheet.queryByText("An earlier list")).toBeNull();
  expect((sheet.getByRole("button", { name: "Move" }) as HTMLButtonElement).disabled).toBe(true);
  await user.click(sheet.getByRole("button", { name: "Go back" }));
  expect(requests.filter((request) => request === "POST /api/v1/moves")).toHaveLength(1);
});

it("keeps paused moves on the page and retries them", async () => {
  const { user, world, requests } = openApp("/watch");
  world.reportMove({
    total: 1,
    waiting: 0,
    moved: 0,
    deferred: 1,
    problems: ["Both paths are still on record."],
  });
  const retry = await screen.findByRole("button", { name: "Retry paused moves" });
  expect(screen.queryByRole("button", { name: "Dismiss move report" })).toBeNull();
  await user.click(retry);
  await waitFor(() => expect(requests).toContain("POST /api/v1/moves/retry"));
  await waitFor(() => expect(screen.queryByText("Retry paused moves")).toBeNull());
});

it("lets a person stop retrying paused moves", async () => {
  const { user, requests, world } = openApp("/watch");
  world.reportMove({
    total: 1,
    moved: 0,
    waiting: 0,
    deferred: 1,
    problems: ["Check /library/.dlish/move-123-source-0"],
  });
  const stop = await screen.findByRole("button", { name: "Stop trying all paused moves" });
  expect(screen.getByText(/partial copies/)).toBeDefined();
  expect(screen.getByText(/move-123-source-0/)).toBeDefined();
  await user.click(stop);
  await waitFor(() => expect(requests).toContain("POST /api/v1/moves/give-up"));
  await screen.findByRole("button", { name: "Dismiss move report" });
  expect(screen.queryByText(/try again automatically/i)).toBeNull();
});
