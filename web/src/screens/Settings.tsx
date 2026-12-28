// Settings, on one page: yt-dlp, downloads, allowed networks, cookies and the account.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { request } from "../api/client";
import type { Settings as SettingsData, Status } from "../api/gen/api";
import { keys, useChange, useCookies, useSession, useSettings, useStatus } from "../api/queries";
import { count, dayName, versionAge } from "../lib/format";
import { siteName } from "../lib/link";
import { OLD_YTDLP_DAYS } from "../ui/Frame";
import { useYtdlpUpdate } from "../ui/jobs";
import { toast, toastError } from "../ui/messages";
import { Field, FormError, LoadError, Loading, Tick, useTitle } from "../ui/parts";

import { Notifications } from "./Notifications";

/** Saves part of the settings, starting from what is in the cache so that quick changes add up. */
function useSaveSettings() {
  const client = useQueryClient();
  return useMutation({
    scope: { id: "settings" },
    mutationFn: (part: Partial<SettingsData>) =>
      request<SettingsData>("PUT", "/settings", {
        ...client.getQueryData<SettingsData>(keys.settings),
        ...part,
      }),
    onSuccess: (saved) => {
      client.setQueryData(keys.settings, saved);
      client.invalidateQueries({ queryKey: keys.status });
      toast("Saved.");
    },
  });
}

export function Settings() {
  const settings = useSettings();
  useTitle("Settings");
  return (
    <div className="wrap pt-7">
      <h1>Settings</h1>
      {settings.isPending ? (
        <Loading />
      ) : settings.isError ? (
        <LoadError error={settings.error} retry={settings.refetch} />
      ) : (
        <>
          <Ytdlp settings={settings.data} />
          <Downloads settings={settings.data} />
          <Networks key={settings.data.allowed_lan.join()} settings={settings.data} />
          <Section
            title="Notifications"
            about="Send a webhook when a download, subscription, yt-dlp update, move or disk needs attention."
          >
            <Notifications />
          </Section>
          <CookieList />
          <SendToDlish />
          <Account />
        </>
      )}
    </div>
  );
}

function Section({
  id,
  title,
  about,
  children,
}: {
  id?: string;
  title: string;
  about: ReactNode;
  children: ReactNode;
}) {
  return (
    <section
      id={id}
      className="mt-7 grid gap-x-12 gap-y-4 border-t border-line pt-6 md:grid-cols-[320px_1fr]"
    >
      <div>
        <h2>{title}</h2>
        <div className="mt-2 text-mute">{about}</div>
      </div>
      <div className="grid max-w-[620px] content-start gap-4">{children}</div>
    </section>
  );
}

function SendToDlish() {
  const address = `${location.origin}/add?url=`;
  // React blocks javascript: props. Give the browser a native bookmark to drag.
  // Never run it here, where the content security policy forbids inline script.
  const bookmark = `javascript:void(window.open(${JSON.stringify(address)}+encodeURIComponent(location.href),"_blank","noopener"))`;
  return (
    <Section title="Send to dlish" about="Check the link in Add, then choose Look it up.">
      <p>
        <b>Browser.</b> Drag{" "}
        <a
          href="/add"
          ref={(node) => node?.setAttribute("href", bookmark)}
          onClick={(event) => {
            event.preventDefault();
            toast("Drag this link to your bookmarks bar, then use it on a video page.");
          }}
        >
          Send to dlish
        </a>{" "}
        to your bookmarks bar. Choose it on a video page.
      </p>
      <p>
        <b>Android.</b> Open dlish over HTTPS in Chrome and install it from the menu. On a video page, choose
        Share, then dlish.
      </p>
      <div>
        <b>iPhone.</b> In Shortcuts, make a shortcut called Send to dlish.
        <ol className="mt-2 list-decimal space-y-1 pl-5">
          <li>Turn on Show in Share Sheet and set the input to URLs.</li>
          <li>Use URL Encode on Shortcut Input.</li>
          <li>
            In a Text action, enter <code className="wrap-anywhere">{address}</code> and insert the encoded
            result right after the equals sign.
          </li>
          <li>Add Open URLs with that text. In Safari, share the page with the shortcut.</li>
        </ol>
      </div>
    </Section>
  );
}

// ---- yt-dlp ----

function Ytdlp({ settings }: { settings: SettingsData }) {
  const client = useQueryClient();
  const { data: status } = useStatus();
  const save = useSaveSettings();
  const update = useYtdlpUpdate(async () => toast("yt-dlp is up to date."));
  const rollback = useMutation({
    mutationFn: () => request<Status>("POST", "/ytdlp/rollback"),
    onSuccess: (next) => {
      client.setQueryData(keys.status, next);
      toast(`Now using yt-dlp ${next.ytdlp.current}.`);
    },
    onError: toastError,
  });
  const ytdlp = status?.ytdlp;
  const age = versionAge(ytdlp?.current ?? "");
  const isBusy = update.isPending || rollback.isPending || ytdlp?.updating;
  return (
    <Section
      title="yt-dlp"
      about="The program that does the downloading. Sites change often, so an old one soon stops working."
    >
      {ytdlp && (
        <p>
          <b>{ytdlp.current}</b>
          {age !== undefined && (
            <span className={age > OLD_YTDLP_DAYS ? "problem" : "text-mute"}>
              {" "}
              {age ? `${count(age, "day")} old` : "made today"}
            </span>
          )}
          {ytdlp.pinned && <span className="text-mute">, kept at this version</span>}
        </p>
      )}
      {ytdlp?.problem && <p className="problem problem-mark">{ytdlp.problem}</p>}
      <div className="flex flex-wrap gap-2">
        <button type="button" className="btn" disabled={isBusy} onClick={() => update.mutate()}>
          {update.isPending || ytdlp?.updating ? "Updating" : "Update now"}
        </button>
        <button type="button" className="btn btn-text" disabled={isBusy} onClick={() => rollback.mutate()}>
          Go back to the version before
        </button>
      </div>
      <Tick
        label="Update by itself. Each version is tested first, and undone if downloads start to fail"
        checked={settings.auto_update}
        onChange={(auto_update) => save.mutate({ auto_update })}
      />
      <Field
        label="Which versions"
        hint="Nightly is what yt-dlp recommends. Stable can be weeks behind a change on a site."
      >
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={settings.ytdlp_channel}
            onChange={(event) => save.mutate({ ytdlp_channel: event.target.value })}
          >
            <option value="nightly">Nightly</option>
            <option value="stable">Stable</option>
          </select>
        )}
      </Field>
      <FormError error={save.error} />
    </Section>
  );
}

// ---- Downloads ----

const MOST_DOWNLOADS = 6;

function Downloads({ settings }: { settings: SettingsData }) {
  const save = useSaveSettings();
  const choices = Array.from(
    { length: Math.max(MOST_DOWNLOADS, settings.max_downloads) },
    (_, index) => index + 1,
  );
  return (
    <Section
      title="Downloads"
      about="dlish takes one video at a time from each site, whatever you choose here, so that sites do not block it."
    >
      <Field label="At the same time">
        {(ids) => (
          <select
            {...ids}
            className="field"
            value={settings.max_downloads}
            onChange={(event) => save.mutate({ max_downloads: Number(event.target.value) })}
          >
            {choices.map((amount) => (
              <option key={amount} value={amount}>
                {count(amount, "download")}
              </option>
            ))}
          </select>
        )}
      </Field>
      <FormError error={save.error} />
    </Section>
  );
}

// ---- Networks ----

function Networks({ settings }: { settings: SettingsData }) {
  const save = useSaveSettings();
  const [text, setText] = useState(settings.allowed_lan.join("\n"));
  return (
    <Section
      id="networks"
      title="Allowed networks"
      about="A link could be made to reach other devices in your home. So dlish downloads from private addresses only if you list them."
    >
      <form
        className="grid gap-4"
        onSubmit={(event) => {
          event.preventDefault();
          save.mutate({ allowed_lan: text.split(/[\s,]+/).filter(Boolean) });
        }}
      >
        <Field
          label="Private networks dlish may download from"
          hint="One on each line, such as 192.168.1.20/32 for one device. Leave it empty for none."
        >
          {(ids) => (
            <textarea
              {...ids}
              className="field font-mono"
              rows={3}
              spellCheck={false}
              value={text}
              onChange={(event) => setText(event.target.value)}
            />
          )}
        </Field>
        <FormError error={save.error} />
        <div>
          <button type="submit" className="btn" disabled={save.isPending}>
            Save networks
          </button>
        </div>
      </form>
    </Section>
  );
}

// ---- Cookies ----

function CookieList() {
  const cookies = useCookies();
  const remove = useChange(
    (site: string) => request("DELETE", `/cookies/${encodeURIComponent(site)}`),
    keys.cookies,
  );
  return (
    <Section
      title="Cookies"
      about="For videos a site shows only to people who are signed in. A cookies file signs in as you, so use a spare account."
    >
      {cookies.isError && <FormError error={cookies.error} />}
      {cookies.data?.length === 0 && <p>No site has cookies. Most never need them.</p>}
      {cookies.data && cookies.data.length > 0 && (
        <ul>
          {cookies.data.map(({ site, last_ok_at }) => (
            <li
              key={site}
              className="flex flex-wrap items-center gap-x-4 border-t border-line py-2 last:border-b"
            >
              <b>{siteName(site)}</b>
              <span className="text-mute">
                {last_ok_at ? `Last worked: ${dayName(last_ok_at)}` : "Not used yet"}
              </span>
              <span className="ml-auto flex">
                <Link to="/cookies" search={{ site }} className="btn btn-text">
                  Replace<span className="sr-only"> the cookies for {siteName(site)}</span>
                </Link>
                <button
                  type="button"
                  className="btn btn-text"
                  disabled={remove.isPending}
                  onClick={() => remove.mutate(site)}
                >
                  Delete<span className="sr-only"> the cookies for {siteName(site)}</span>
                </button>
              </span>
            </li>
          ))}
        </ul>
      )}
      <FormError error={remove.error} />
      <div>
        <Link to="/cookies" className="btn">
          Add cookies for a site
        </Link>
      </div>
    </Section>
  );
}

// ---- Account ----

function Account() {
  const client = useQueryClient();
  const { data: session } = useSession();
  const { data: status } = useStatus();
  const signOut = useMutation({
    mutationFn: () => request("DELETE", "/session"),
    // Nothing of what was on screen may outlive the session.
    onSuccess: () => client.resetQueries(),
    onError: toastError,
  });
  return (
    <Section title="Account" about="The only account on this dlish.">
      <p>
        Signed in as <b>{session?.username}</b>
      </p>
      <div>
        <button type="button" className="btn" disabled={signOut.isPending} onClick={() => signOut.mutate()}>
          Sign out
        </button>
      </div>
      {status && <p className="text-[13px] text-mute">dlish {status.version}</p>}
    </Section>
  );
}
