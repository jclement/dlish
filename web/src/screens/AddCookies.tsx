// Adding a cookies file for one site: how to make one, why to use a spare account, and the upload.
// Reached from a failure, which then tries again, or from Settings.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { putText, request } from "../api/client";
import type { Cookies, Item } from "../api/gen/api";
import { keys } from "../api/queries";
import { siteName, siteOf } from "../lib/link";
import { toast } from "../ui/messages";
import { Field, FormError, useTitle } from "../ui/parts";

/** What to go back to: a stuck item, or a link that could not be looked up. */
export interface CookiesFor {
  site?: string;
  item?: number;
  url?: string;
}

export function AddCookies({ site: knownSite = "", item, url }: CookiesFor) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const [typedSite, setTypedSite] = useState("");
  const typed = typedSite.trim().toLowerCase();
  const site = knownSite || siteOf(typed.includes("://") ? typed : `https://${typed}`);
  const name = site ? siteName(site) : "the site";
  useTitle("Add cookies");

  const save = useMutation({
    mutationFn: async (file: File) => {
      if (!site) throw new Error("Write the site first, such as example.com.");
      await putText<Cookies>(`/cookies/${encodeURIComponent(site)}`, await file.text());
      if (!item) return;
      const { job } = await request<Item>("GET", `/items/${item}`);
      if (job) await request("POST", `/jobs/${job.id}/retry`);
    },
    onSuccess: () => {
      client.invalidateQueries({ queryKey: keys.cookies });
      client.invalidateQueries({ queryKey: keys.home });
      client.removeQueries({ queryKey: keys.lookup });
      toast(item ? `Cookies saved. Trying ${name} again now.` : "Cookies saved.");
      if (url) navigate({ to: "/add", search: { url } });
      else navigate({ to: item ? "/" : "/settings" });
    },
  });

  return (
    <div className="wrap grid max-w-[760px] gap-5 pt-7">
      <h1>{knownSite ? `Add cookies for ${name}` : "Add cookies for a site"}</h1>
      <p>With a cookies file, dlish can see what {name} shows only to people who are signed in.</p>
      {!knownSite && (
        <Field label="Site" hint="As in the address bar, such as example.com.">
          {(ids) => (
            <input
              {...ids}
              className="field"
              inputMode="url"
              autoCapitalize="none"
              value={typedSite}
              onChange={(event) => setTypedSite(event.target.value)}
            />
          )}
        </Field>
      )}
      <ol className="steps">
        <li>Sign in to {name} in a private window, with an account you could afford to lose.</li>
        <li>
          Export its cookies as <code>cookies.txt</code> with a browser extension, then close the window.
        </li>
        <li>Add the file here.{(item || url) && " dlish tries again straight away."}</li>
      </ol>
      <p className="border-y border-line py-3">
        <b>Why a spare account:</b> a site can suspend accounts used for downloading, and the file signs in as
        you. It stays in <code>/config</code>, is used for this site only, and is never shown again.
      </p>
      <FormError error={save.error} />
      <div className="flex flex-wrap items-center gap-3">
        <label className="btn btn-go min-h-13 cursor-pointer text-[17px] has-[:focus-visible]:outline-3 has-[:focus-visible]:outline-offset-3 has-[:focus-visible]:outline-ink">
          {save.isPending ? "Saving" : "Add cookies.txt"}
          <input
            type="file"
            accept=".txt,text/plain"
            className="sr-only"
            disabled={save.isPending}
            onChange={(event) => {
              const file = event.target.files?.[0];
              if (file) save.mutate(file);
              event.target.value = ""; // so that choosing the same file again still counts
            }}
          />
        </label>
        <Link to={item || url ? "/" : "/settings"} className="btn btn-text">
          Not now
        </Link>
      </div>
    </div>
  );
}
