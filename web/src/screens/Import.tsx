import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { request } from "../api/client";
import type { ImportChoice, ImportScan, ImportStatus } from "../api/gen/api";
import { useLibraries } from "../api/queries";
import { count } from "../lib/format";
import { FormError, Loading } from "../ui/parts";

export function ImportVideos() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="btn" onClick={() => setOpen(true)}>
        Import from disk
      </button>
      {open && <ImportSheet close={() => setOpen(false)} />}
    </>
  );
}

function ImportSheet({ close }: { close: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const libraries = useLibraries();
  const client = useQueryClient();
  const [library, choose] = useState(0);
  const [folder, setFolder] = useState("");
  const [site, setSite] = useState("");
  const [picked, setPicked] = useState(new Set<number>());
  const [manage, setManage] = useState(false);
  const [filter, search] = useState("");
  const [page, setPage] = useState(0);
  const [id, setId] = useState("");
  const url = `/imports/${id}`;
  const status = useQuery({
    queryKey: ["import", id],
    enabled: !!id,
    gcTime: 0,
    retry: false,
    queryFn: ({ signal }) => request<ImportStatus>("GET", url, undefined, signal),
    refetchInterval: ({ state }) =>
      state.data?.phase === "scanning" || state.data?.phase === "saving" ? 750 : false,
  });
  const scan = useMutation({
    mutationFn: (body: ImportScan) => request<ImportStatus>("POST", "/imports", body),
    onSuccess: (answer) => setId(answer.id),
  });
  const save = useMutation({
    mutationFn: (body: ImportChoice) => request("POST", url, body),
    onSuccess: () => {
      search("");
      setPage(0);
      void status.refetch();
    },
  });
  const result = status.data;
  const done = result?.phase === "done";
  const ready = result?.phase === "ready" && !save.isSuccess;
  const busy = result?.phase === "scanning" || result?.phase === "saving" || (save.isSuccess && !done);
  useEffect(() => {
    dialog.current?.showModal();
  }, []);
  useEffect(() => {
    if (!id) return;
    return () => {
      void request("DELETE", `/imports/${id}`).catch(() => {});
    };
  }, [id]);
  useEffect(() => {
    if (done) void client.invalidateQueries({ queryKey: ["items"] });
  }, [client, done]);
  const rows = result?.entries ?? [];
  const videos = rows.filter((e) => e.source !== "archive.txt").length;
  const matches = rows
    .map((entry, i) => ({ entry, i }))
    .filter(({ entry: e }) =>
      [e.title, e.path, e.video_id, e.site, e.source, e.problem]
        .join(" ")
        .toLowerCase()
        .includes(filter.trim().toLowerCase()),
    );
  const available = matches.filter(({ entry }) => !entry.problem);
  const all = available.every(({ i }) => picked.has(i));
  function select(ids: number[], on: boolean) {
    const next = new Set(picked);
    for (const i of ids) {
      if (on) next.add(i);
      else next.delete(i);
    }
    setPicked(next);
  }
  const libraryID = library || libraries.data?.find((l) => l.is_default)?.id || libraries.data?.[0]?.id || 0;
  return (
    <dialog
      className="sheet"
      ref={dialog}
      aria-labelledby="import-title"
      onClose={close}
      onCancel={(event) => {
        if (scan.isPending) event.preventDefault();
      }}
    >
      <div className="grid min-w-0 gap-4 p-4 md:p-6">
        <h2 id="import-title">Import from disk</h2>
        {!id && (
          <>
            <p>
              Find videos and sidecars in a library. Files stay where they are. Nothing is downloaded or
              changed on disk.
            </p>
            <label className="grid min-w-0 gap-1">
              Library to scan
              <select
                className="field min-w-0"
                value={libraryID}
                onChange={(e) => choose(Number(e.target.value))}
              >
                {libraries.data?.map((l) => (
                  <option key={l.id} value={l.id}>
                    {l.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="grid min-w-0 gap-1">
              Folder inside the library
              <input
                className="field min-w-0"
                placeholder="Whole library"
                value={folder}
                onChange={(e) => setFolder(e.target.value)}
              />
            </label>
            <label className="grid min-w-0 gap-1">
              Site for names ending in [id]
              <input
                className="field min-w-0"
                placeholder="youtube"
                value={site}
                onChange={(e) => setSite(e.target.value)}
              />
            </label>
            <p>
              Leave the site blank to use only .info.json, dlish NFO files and archive.txt. Use the site name
              from yt-dlp, such as youtube or vimeo.
            </p>
          </>
        )}
        <FormError error={scan.error ?? status.error ?? save.error ?? libraries.error ?? result?.problem} />
        {id && (!result || busy) && !status.error && (
          <Loading>
            {result?.phase === "scanning"
              ? `Looking for videos · ${result.count} found`
              : save.isSuccess
                ? `Recording ${result?.count ?? 0} of ${picked.size}`
                : "Opening the list"}
          </Loading>
        )}
        {(ready || done) && !result?.problem && (
          <>
            <p role="status">
              {done
                ? `Recorded ${rows.filter((e) => e.saved).length} of ${picked.size} selected.`
                : `${count(videos, "video")} and ${count(rows.length - videos, "archive entry", "archive entries")} found.`}
            </p>
            {ready && rows.length > videos && (
              <p>Selected archive entries are marked as already seen. Subscriptions will skip them.</p>
            )}
            {rows.length > 0 && (
              <>
                <input
                  type="search"
                  className="field w-full min-w-0"
                  aria-label="Search the scan"
                  placeholder="Search the scan"
                  value={filter}
                  onChange={(e) => {
                    search(e.target.value);
                    setPage(0);
                  }}
                />
                {ready && (
                  <button
                    className="btn"
                    type="button"
                    disabled={!available.length}
                    onClick={() =>
                      select(
                        available.map((r) => r.i),
                        !all,
                      )
                    }
                  >
                    {all && available.length ? "Clear matching" : "Select matching"} ({available.length})
                  </button>
                )}
                <ul className="grid min-w-0 divide-y divide-line">
                  {matches.slice(page * 50, page * 50 + 50).map(({ entry: e, i }) => (
                    <li key={`${e.path}-${i}`} className="min-w-0 py-3 [overflow-wrap:anywhere]">
                      <div className="flex items-start gap-3">
                        {ready && !e.problem && (
                          <input
                            className="mt-1"
                            type="checkbox"
                            id={`import-row-${i}`}
                            aria-label={e.title}
                            checked={picked.has(i)}
                            onChange={(event) => select([i], event.target.checked)}
                          />
                        )}
                        <span className="grid min-w-0 gap-1">
                          <strong>
                            {ready && !e.problem ? (
                              <label htmlFor={`import-row-${i}`}>{e.title}</label>
                            ) : (
                              e.title || e.path
                            )}
                          </strong>
                          {e.title && <span>{e.path}</span>}
                          <span className="text-sm">
                            {[e.site, e.video_id, e.source].filter(Boolean).join(" · ")}
                          </span>
                          {e.sidecars.length > 0 && <span className="text-sm">{e.sidecars.join(", ")}</span>}
                          {e.problem ||
                            (e.saved
                              ? "Recorded"
                              : done
                                ? "Left out"
                                : e.relink
                                  ? "Update the existing record"
                                  : e.source === "archive.txt"
                                    ? "Mark as seen"
                                    : "")}
                        </span>
                      </div>
                    </li>
                  ))}
                </ul>
                {!matches.length && <p>No matches.</p>}
                {matches.length > 50 && (
                  <div className="flex flex-wrap gap-2">
                    <button type="button" className="btn" disabled={!page} onClick={() => setPage(page - 1)}>
                      Previous
                    </button>
                    <button
                      type="button"
                      className="btn"
                      disabled={(page + 1) * 50 >= matches.length}
                      onClick={() => setPage(page + 1)}
                    >
                      Next
                    </button>
                  </div>
                )}
              </>
            )}
          </>
        )}
      </div>
      <div className="sticky bottom-0 grid gap-3 border-t border-line bg-bg p-4">
        {ready && rows.some((e, i) => picked.has(i) && e.source !== "archive.txt") && (
          <label className="flex items-start gap-2 text-sm">
            <input
              type="checkbox"
              className="mt-1"
              checked={manage}
              onChange={(e) => setManage(e.target.checked)}
            />
            Allow dlish to move or delete these videos and sidecars, including for subscription limits and
            cleanup of old copies.
          </label>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className="btn" disabled={scan.isPending} onClick={close}>
            {busy ? "Stop" : done ? "Done" : "Cancel"}
          </button>
          {!id && (
            <button
              type="button"
              className="btn btn-go"
              disabled={!libraryID || scan.isPending}
              onClick={() => scan.mutate({ library_id: libraryID, folder, site })}
            >
              Scan folder
            </button>
          )}
          {ready && (
            <button
              type="button"
              className="btn btn-go"
              disabled={!picked.size || save.isPending}
              onClick={() => save.mutate({ rows: [...picked], manage })}
            >
              Import selected ({picked.size})
            </button>
          )}
        </div>
      </div>
    </dialog>
  );
}
