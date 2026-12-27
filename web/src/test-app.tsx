// Runs the whole app in a unit test against a mock world, with the network and the event stream
// replaced. Tests then do what a person does and look at what a person sees.
import { QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, RouterProvider } from "@tanstack/react-router";
import { act, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { vi } from "vitest";
import { type Scenario, World } from "../mock/world";
import type { Event } from "./api/gen/api";
import { createQueryClient } from "./api/queries";
import { createAppRouter } from "./router";

/** An event stream fed by a world. Tests can also break it. */
export class FakeEventSource extends EventTarget {
  static readonly CLOSED = 2;
  static all: FakeEventSource[] = [];
  static world: World | undefined;
  readyState = 1;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  private stop: (() => void) | undefined;

  constructor(readonly url: string) {
    super();
    FakeEventSource.all.push(this);
    queueMicrotask(() => {
      this.onopen?.();
      this.stop = FakeEventSource.world?.subscribe((event) => this.receive(event));
    });
  }

  receive(event: Event) {
    act(() => void this.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(event) })));
  }

  /** Refuses the connection for good, as an HTTP error does. */
  refuse() {
    this.close();
    act(() => this.onerror?.());
  }

  close() {
    this.stop?.();
    this.readyState = FakeEventSource.CLOSED;
  }
}

export function openApp(path: string, scenario: Scenario = "normal") {
  const world = new World(scenario);
  const requests: string[] = [];
  FakeEventSource.world = world;
  FakeEventSource.all = [];
  vi.stubGlobal("EventSource", FakeEventSource);
  vi.stubGlobal("fetch", (input: string, init?: RequestInit) => {
    requests.push(`${init?.method} ${input}`);
    return world.handle(new Request(new URL(input, "http://mock"), init));
  });
  const client = createQueryClient();
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }));
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { world, requests, router, client, user: userEvent.setup() };
}
