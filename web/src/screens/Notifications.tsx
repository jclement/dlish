import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { request } from "../api/client";
import type { Notifications as Saved } from "../api/gen/api";
import { Field, FormError, LoadError, Loading, Tick } from "../ui/parts";

const key = ["notifications"];

export function Notifications() {
  const query = useQuery({
    queryKey: key,
    queryFn: () => request<Saved>("GET", "/notifications"),
    refetchInterval: 30000,
  });
  if (query.isPending) return <Loading />;
  if (query.isError) return <LoadError error={query.error} retry={query.refetch} />;
  return <Webhook saved={query.data} />;
}

function Webhook({ saved }: { saved: Saved }) {
  const client = useQueryClient();
  const [address, setAddress] = useState("");
  const [format, setFormat] = useState(saved.format);
  const [problems, setProblems] = useState(saved.problems);
  const [videos, setVideos] = useState(saved.videos);
  const changed =
    address !== "" || format !== saved.format || problems !== saved.problems || videos !== saved.videos;
  const test = useMutation({
    mutationFn: () => request<string>("POST", "/notifications/test"),
    onSuccess: () => client.invalidateQueries({ queryKey: key }),
  });
  const save = useMutation({
    mutationFn: (remove: boolean) =>
      remove
        ? request<Saved>("DELETE", "/notifications")
        : request<Saved>("PUT", "/notifications", {
            address,
            format,
            problems,
            videos,
            origin: window.location.origin,
          }),
    onSuccess: (next) => {
      client.setQueryData(key, next);
      setAddress("");
      setFormat(next.format);
      setProblems(next.problems);
      setVideos(next.videos);
      test.reset();
    },
  });
  return (
    <fieldset disabled={save.isPending || test.isPending} className="grid gap-3">
      <Field
        label="Webhook address"
        hint={
          saved.saved
            ? "Leave blank to keep the saved address."
            : "Use HTTPS unless you trust the network. The address may contain a secret."
        }
      >
        {(ids) => (
          <input
            {...ids}
            type="password"
            autoComplete="off"
            className="field"
            value={address}
            onChange={(e) => setAddress(e.target.value)}
          />
        )}
      </Field>
      <Field label="Format">
        {(ids) => (
          <select {...ids} className="field" value={format} onChange={(e) => setFormat(e.target.value)}>
            <option value="json">JSON</option>
            <option value="ntfy">ntfy</option>
            <option value="discord">Discord</option>
            <option value="slack">Slack</option>
          </select>
        )}
      </Field>
      <div className="flex flex-wrap gap-x-6">
        <Tick label="Problems" checked={problems} onChange={setProblems} />
        <Tick label="New videos" checked={videos} onChange={setVideos} />
      </div>
      <div className="flex flex-wrap gap-2">
        <button
          type="button"
          className="btn"
          disabled={!changed || (!address && !saved.saved)}
          onClick={() => save.mutate(false)}
        >
          Save notifications
        </button>
        <button
          type="button"
          className="btn"
          disabled={!saved.saved || changed}
          onClick={() => test.mutate()}
        >
          {test.isPending ? "Testing…" : "Test"}
        </button>
        {saved.saved && (
          <button type="button" className="btn btn-text" onClick={() => save.mutate(true)}>
            Remove address
          </button>
        )}
      </div>
      <p role="status">
        {!changed && test.data ? test.data : saved.saved ? "Address saved." : "No address saved."}
      </p>
      <FormError error={save.error ?? test.error ?? saved.failure} />
    </fieldset>
  );
}
