import { screen, waitFor } from "@testing-library/react";
import { expect, it } from "vitest";
import { sharedLink } from "./lib/link";
import { openApp } from "./test-app";

const link = "https://www.youtube.com/watch?v=MOCK-new&t=2%2B3#part";
const box = () => screen.findByLabelText<HTMLInputElement>("Link to a video, playlist or channel");

it("takes only the first explicit web address, preferring the URL over the text", () => {
  expect(sharedLink(link, "https://other.example/")).toBe(link);
  expect(sharedLink("", `A title\n(${link}) and http://next.example`)).toBe(link);
  expect(sharedLink("bad", "See HTTP://example.com/a(b).")).toBe("HTTP://example.com/a(b)");
  expect(sharedLink("", "https://? http://example.com/")).toBe("http://example.com/");
  for (const value of [
    "example.com",
    "//example.com",
    "file:///test",
    "javascript:alert(1)",
    "ftp://x.test",
  ]) {
    expect(sharedLink(value, value)).toBe("");
  }
});

it("replaces the shared address and waits for Look it up", async () => {
  const { router, requests, user } = openApp(`/add?url=${encodeURIComponent(link)}`);
  expect((await box()).value).toBe(link);
  await waitFor(() => expect(router.history.location.href).toBe("/add"));
  expect(router.history.length).toBe(1);
  expect(requests.filter((r) => r.startsWith("POST"))).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Look it up" }));
  await waitFor(() => expect(requests.filter((r) => r.endsWith("/lookup"))).toHaveLength(1));
  expect(router.history.location.href).toBe("/add");
  expect(router.history.length).toBe(1);
  expect(JSON.stringify(router.history.location.state)).not.toContain("MOCK-new");
});

it("keeps the draft through sign-in without following a return address", async () => {
  const { router, requests, user } = openApp(
    `/add?url=&text=Title+${encodeURIComponent(link)}&next=https://other.example/`,
    "signed-out",
  );
  await user.type(await screen.findByLabelText("Name"), "sam");
  expect(router.history.location.href).toBe("/add");
  await user.type(screen.getByLabelText("Password"), "password{Enter}");
  expect((await box()).value).toBe(link);
  expect(router.history.location.href).toBe("/add");
  expect(requests.filter((r) => r.endsWith("/lookup"))).toEqual([]);
  await user.click(screen.getByRole("link", { name: "Settings" }));
  await screen.findByRole("heading", { name: "Settings" });
  router.history.back();
  expect((await box()).value).toBe("");
});

it("discards a non-web URL without looking it up", async () => {
  const { requests, router } = openApp("/add?url=javascript%3Aalert(1)");
  expect((await box()).value).toBe("");
  expect(requests.some((r) => r.endsWith("/lookup"))).toBe(false);
  expect(router.history.location.href).toBe("/add");
});

it("offers a draggable bookmark using only this origin and the page address", async () => {
  const { user, router } = openApp("/settings?token=secret");
  const bookmark = await screen.findByRole("link", { name: "Send to dlish" });
  const href = bookmark.getAttribute("href") ?? "";
  expect(href).toMatch(/^javascript:/);
  expect(href).toContain(`${location.origin}/add?url=`);
  expect(href).toContain("encodeURIComponent(location.href)");
  expect(href).not.toContain("secret");
  await user.click(bookmark);
  expect(router.state.location.pathname).toBe("/settings");
});
