// Serves a mock World to a browser from `vite` or `vite preview`. Loaded only when DLISH_MOCK=1.
//
// Opening any page with ?mock=<scenario> starts a fresh world and remembers it in a cookie, so
// each browser profile, and each end-to-end test, has its own.
import { readFile } from "node:fs/promises";
import type { IncomingMessage, ServerResponse } from "node:http";
import { text } from "node:stream/consumers";
import type { Connect, Plugin } from "vite";
import { SCENARIOS, type Scenario, World } from "./world.ts";

const COOKIE = "dlish_mock";

/** What the real server should send. Running against it here proves the bundle needs nothing more. */
const CONTENT_SECURITY_POLICY =
  "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; manifest-src 'self'; media-src 'self' blob:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'";

const worlds = new Map<string, World>();
let lastWorld = 0;

function worldFor(req: IncomingMessage): World {
  const id = new RegExp(`${COOKIE}=(\\w+)`).exec(req.headers.cookie ?? "")?.[1] ?? "shared";
  let world = worlds.get(id);
  if (!world) {
    world = new World();
    worlds.set(id, world);
  }
  return world;
}

/** Starts a world when a page is opened with ?mock=. */
function chooseWorld(req: IncomingMessage, res: ServerResponse) {
  const scenario = new URL(req.url ?? "/", "http://mock").searchParams.get("mock");
  if (!scenario || !(scenario in SCENARIOS)) return;
  const id = `w${++lastWorld}`;
  worlds.set(id, new World(scenario as Scenario));
  res.setHeader("Set-Cookie", `${COOKIE}=${id}; Path=/; SameSite=Strict`);
}

function streamEvents(world: World, req: IncomingMessage, res: ServerResponse) {
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-store" });
  const stop = world.subscribe((event) => res.write(`data: ${JSON.stringify(event)}\n\n`));
  req.on("close", stop);
}

const clip = readFile(new URL("./clip.webm", import.meta.url));

/** Sends the clip, or the part asked for: without that a browser cannot seek. */
async function sendClip(req: IncomingMessage, res: ServerResponse) {
  const content = await clip;
  const [, from, to] = /bytes=(\d+)-(\d*)/.exec(req.headers.range ?? "") ?? [];
  const start = Number(from ?? 0);
  const end = to ? Math.min(Number(to), content.length - 1) : content.length - 1;
  res.writeHead(from ? 206 : 200, {
    "Content-Type": "video/webm",
    "Accept-Ranges": "bytes",
    "Content-Length": end - start + 1,
    ...(from ? { "Content-Range": `bytes ${start}-${end}/${content.length}` } : {}),
  });
  res.end(content.subarray(start, end + 1));
}

// ---- The clip in pieces ----

/** The clip repackaged as MP4: a header, and a piece for each key frame, every four seconds. */
const pieces = readFile(new URL("./clip.mp4", import.meta.url)).then((content) => {
  const starts: number[] = [];
  for (let at = 0; at < content.length; at += content.readUInt32BE(at))
    if (content.toString("latin1", at + 4, at + 8) === "moof") starts.push(at);
  return {
    header: content.subarray(0, starts[0]),
    list: starts.map((start, n) => content.subarray(start, starts[n + 1])),
  };
});
const PIECE_SECONDS = 4;

/** Sends what the real server does for a repackaged and for a converted video. Here they are the same. */
async function sendPiece(name: string, res: ServerResponse) {
  const { header, list } = await pieces;
  if (name === "index.m3u8") {
    const lines = list.map((_, n) => `#EXTINF:${PIECE_SECONDS}.000,\n${n}.m4s\n`);
    res.writeHead(200, { "Content-Type": "application/vnd.apple.mpegurl" });
    res.end(
      `#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-TARGETDURATION:${PIECE_SECONDS}\n` +
        `#EXT-X-MAP:URI="header.mp4"\n${lines.join("")}#EXT-X-ENDLIST\n`,
    );
    return;
  }
  const content = name === "header.mp4" ? header : list[Number.parseInt(name, 10)];
  res.writeHead(content ? 200 : 404, { "Content-Type": "video/mp4" });
  res.end(content);
}

const middleware =
  (policy?: string): Connect.NextHandleFunction =>
  async (req, res, next) => {
    if (!req.url?.startsWith("/api/v1/")) {
      chooseWorld(req, res);
      if (policy) res.setHeader("Content-Security-Policy", policy);
      return next();
    }
    if (/^\/api\/v1\/items\/\d+\/file$/.test(req.url)) return sendClip(req, res);
    const [, piece] = /^\/api\/v1\/items\/\d+\/(?:remux|convert\/\w+)\/([\w.]+)/.exec(req.url) ?? [];
    if (piece) return sendPiece(piece, res);
    const world = worldFor(req);
    if (req.url === "/api/v1/events") return streamEvents(world, req, res);
    const hasBody = req.method !== "GET" && req.method !== "HEAD";
    const response = await world.handle(
      new Request(new URL(req.url, "http://mock"), {
        method: req.method,
        ...(hasBody ? { body: await text(req) } : {}),
      }),
    );
    res.writeHead(response.status, Object.fromEntries(response.headers));
    res.end(await response.text());
  };

export function mockApi(): Plugin {
  const timer = setInterval(() => {
    for (const world of worlds.values()) if (world.isWatched) world.tick();
  }, 1000);
  timer.unref();
  return {
    name: "dlish-mock",
    configureServer: (server) => void server.middlewares.use(middleware()),
    configurePreviewServer: (server) => void server.middlewares.use(middleware(CONTENT_SECURITY_POLICY)),
  };
}
