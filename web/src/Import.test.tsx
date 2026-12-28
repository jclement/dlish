import { screen, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { openApp } from "./test-app";

it("reviews a scan, selects across filters and starts each import without permission to delete", async () => {
  const { user, world, requests } = openApp("/videos");
  async function scan() {
    await user.click(await screen.findByRole("button", { name: "Import from disk" }));
    const dialog = within(await screen.findByRole("dialog"));
    await user.type(dialog.getByLabelText("Folder inside the library"), "Trips");
    await user.click(dialog.getByRole("button", { name: "Scan folder" }));
    await dialog.findByText("Already known.");
    return dialog;
  }
  const first = await scan();
  expect(first.getByText(/3 videos and 1 archive entry/)).toBeDefined();
  expect(first.getByText(/Evening ferry.en.srt/)).toBeDefined();
  expect(first.getByText(/Update the existing/)).toBeDefined();
  expect(first.getAllByRole("checkbox")).toHaveLength(3);
  await user.click(first.getByRole("checkbox", { name: "Evening ferry" }));
  const permission = first.getByRole("checkbox", { name: /Allow dlish/ }) as HTMLInputElement;
  expect(permission.checked).toBe(false);
  await user.click(permission);
  await user.type(first.getByRole("searchbox"), "archive");
  await user.click(first.getByRole("button", { name: /Select matching/ }));
  expect(requests).not.toContain("POST /api/v1/imports/1");
  await user.click(first.getByRole("button", { name: "Import selected (2)" }));
  await first.findByText(/Recorded 2 of 2/);
  expect(world.importChoice).toEqual({ rows: [0, 3], manage: true });
  await user.click(first.getByRole("button", { name: "Done" }));
  const second = await scan();
  await user.click(second.getByRole("checkbox", { name: "Harbour" }));
  await user.click(second.getByRole("button", { name: "Import selected (1)" }));
  await second.findByText(/Recorded 1 of 1/);
  expect(world.importChoice).toEqual({ rows: [1], manage: false });
});

it("keeps a choice across pages and stops an unfinished scan", async () => {
  const { user, world, requests } = openApp("/videos");
  const handle = world.handle.bind(world);
  let scanning = false;
  world.handle = async (request) => {
    const response = await handle(request);
    if (request.method !== "GET" || !request.url.endsWith("/imports/1")) return response;
    const { data } = await response.json();
    data.entries = Array.from({ length: 125 }, (_, i) => ({
      ...data.entries[0],
      title: `Trip ${i}`,
      path: `Trip ${i}.mp4`,
    }));
    if (scanning) data.phase = "scanning";
    return Response.json({ data });
  };
  async function open() {
    await user.click(await screen.findByRole("button", { name: "Import from disk" }));
    const sheet = within(await screen.findByRole("dialog"));
    await user.click(sheet.getByRole("button", { name: "Scan folder" }));
    return sheet;
  }
  const first = await open();
  await user.click(await first.findByRole("checkbox", { name: "Trip 0" }));
  await user.click(first.getByRole("button", { name: "Next" }));
  await user.click(first.getByRole("checkbox", { name: "Trip 50" }));
  await user.click(first.getByRole("button", { name: "Previous" }));
  expect((first.getByRole("checkbox", { name: "Trip 0" }) as HTMLInputElement).checked).toBe(true);
  expect(first.getByRole("button", { name: "Import selected (2)" })).toBeDefined();
  await user.click(first.getByRole("button", { name: "Cancel" }));
  scanning = true;
  const second = await open();
  await user.click(await second.findByRole("button", { name: "Stop" }));
  expect(requests.filter((r) => r === "DELETE /api/v1/imports/1")).toHaveLength(2);
  expect(requests).not.toContain("POST /api/v1/imports/1");
});
