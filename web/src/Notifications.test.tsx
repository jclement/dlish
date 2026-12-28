import { screen } from "@testing-library/react";
import { expect, it } from "vitest";
import { openApp } from "./test-app";

it("keeps the saved address private and tests the saved webhook", async () => {
  const { user, requests } = openApp("/settings");
  const field = await screen.findByLabelText("Webhook address");
  expect((screen.getByLabelText("Problems") as HTMLInputElement).checked).toBe(true);
  expect((screen.getByLabelText("New videos") as HTMLInputElement).checked).toBe(false);
  await user.type(field, "https://example.test/token");
  await user.click(screen.getByLabelText("New videos"));
  await user.click(screen.getByRole("button", { name: "Save notifications" }));
  await screen.findByText("Address saved.");
  expect((field as HTMLInputElement).value).toBe("");
  await user.click(screen.getByRole("button", { name: "Test" }));
  await screen.findByText(/HTTP 204/);
  expect(requests).toContain("POST /api/v1/notifications/test");
  await user.click(screen.getByRole("button", { name: "Remove address" }));
  await screen.findByText("No address saved.");
});

it("clears a delivery warning as soon as Test succeeds", async () => {
  const { user, client } = openApp("/settings");
  await screen.findByLabelText("Webhook address");
  client.setQueryData(["notifications"], {
    saved: true,
    format: "json",
    videos: false,
    problems: true,
    failure: "Could not deliver a problem notification.",
  });
  await screen.findByText("Could not deliver a problem notification.");
  await user.click(screen.getByRole("button", { name: "Test" }));
  await screen.findByText(/HTTP 204/);
  expect(screen.queryByText("Could not deliver a problem notification.")).toBeNull();
});
