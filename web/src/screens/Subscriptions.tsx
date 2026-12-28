// Subscriptions: every channel and playlist dlish keeps checking, and one of them in full. Side by
// side on a wide screen, and one after the other on a phone.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useRef } from "react";
import { ApiError, request } from "../api/client";
import type { LeftOut, Subscription, SubscriptionChange } from "../api/gen/api";
import { keys, useLibraries, useSubscription, useSubscriptions } from "../api/queries";
import { ago, bytes, count } from "../lib/format";
import { siteName } from "../lib/link";
import { useLeaveWhenGone } from "../ui/gone";
import { useSiteRetry } from "../ui/jobs";
import { toast, toastError } from "../ui/messages";
import { LoadError, Loading, Tape, Thumb, useTitle } from "../ui/parts";
import { Selectable, SelectButton, useSelection } from "../ui/selecting";
import { EarlierCopy, hasEarlierCopy, VideoRow } from "../ui/video";
import { QualityOptions } from "./addParts";
import { DeleteSelected } from "./DeleteQuestion";
import { EndShow } from "./EndShow";
import { Keeping } from "./Keeping";
import { KeepQuestion, unclearText } from "./KeepQuestion";
import { GetSubtitles } from "./Subtitles";

export function Subscriptions({ show }: { show: number | undefined }) {
  const list = useSubscriptions();
  const selection = useSelection(list.data ?? [], ({ id }) => id);
  useTitle("Subscriptions");
  if (list.isPending || list.isError || !list.data.length) {
    return (
      <div className="wrap">
        <h1 className="pt-7.5">Subscriptions</h1>
        {list.isPending ? (
          <Loading />
        ) : list.isError ? (
          <LoadError error={list.error} retry={list.refetch} />
        ) : (
          <Empty />
        )}
      </div>
    );
  }
  // A wide screen has room for one beside the list, so it opens the first.
  const open = show ?? list.data[0]?.id;
  return (
    <div className="wrap grid items-start gap-x-12 pt-7.5 md:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
      {/* On a phone the open one takes the list's place, and this still names the page. */}
      <h1 className={`mb-4 md:col-span-2 ${show ? "sr-only md:not-sr-only md:mb-4" : ""}`}>Subscriptions</h1>
      <div className={show ? "hidden md:block" : ""}>
        <p className="mb-3">
          <SelectButton selection={selection} />
        </p>
        <ul className="border-b border-line">
          {list.data.map((one) => (
            <li key={one.id} className="border-t border-line">
              <Selectable selection={selection} one={one} name={one.title}>
                <Row subscription={one} isOpen={one.id === open} />
              </Selectable>
            </li>
          ))}
        </ul>
        <DeleteSelected
          selection={selection}
          scopeOf={(picked) => ({ subscription_ids: picked.map(({ id }) => id) })}
          nameOf={(picked) => (picked.length === 1 ? (picked[0]?.title ?? "") : count(picked.length, "show"))}
        />
        <p className="mt-4 text-mute">
          To add one, paste the link of a channel or playlist on <Link to="/">Home</Link>.
        </p>
      </div>
      <div className={show ? "" : "hidden md:block"}>
        <Link to="/subscriptions" className="flex min-h-11 items-center md:hidden">
          Back to all subscriptions
        </Link>
        {open && <Details key={open} id={open} />}
      </div>
    </div>
  );
}

function Empty() {
  return (
    <div className="mt-4 max-w-[62ch]">
      <h2>You have no subscriptions yet</h2>
      <p className="mt-2">
        Paste the link of a channel or playlist on <Link to="/">Home</Link> and choose Subscribe. dlish then
        checks it for new videos and files them.
      </p>
    </div>
  );
}

// ---- The list ----

function State({ subscription }: { subscription: Subscription }) {
  const { problem, paused, checking, new_count: fresh, waiting_count: waiting } = subscription;
  if (paused) return <b>Paused</b>;
  if (problem || subscription.login_site) return <b className="problem problem-mark">Needs a look</b>;
  if (checking) return <span>Checking now</span>;
  if (fresh) return <b>{fresh.toLocaleString("en")} new today</b>;
  if (waiting) return <span className="text-mute">{waiting.toLocaleString("en")} waiting</span>;
  return <span className="text-mute">{count(subscription.item_count, "video")}</span>;
}

function Row({ subscription, isOpen }: { subscription: Subscription; isOpen: boolean }) {
  return (
    <Link
      to="/subscriptions"
      search={{ show: subscription.id }}
      resetScroll={false}
      aria-current={isOpen ? "true" : undefined}
      className={`grid grid-cols-[96px_1fr] items-center gap-3.5 py-3 no-underline hover:underline ${isOpen ? "md:bg-panel" : ""}`}
    >
      <Thumb src={subscription.latest[0]?.media.thumbnail} isGrey={subscription.paused} />
      <span>
        <span className="block font-[650]">{subscription.title}</span>
        <span className="mt-1 flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[13px]">
          <State subscription={subscription} />
          <Tape id={subscription.library_id} plain />
        </span>
      </span>
    </Link>
  );
}

// ---- One subscription ----

function Details({ id }: { id: number }) {
  const found = useSubscription(id);
  const { data: subscription, error, isPending, refetch } = found;
  const navigate = useNavigate();
  const isGone = useLeaveWhenGone(found, () => navigate({ to: "/subscriptions", replace: true }));
  if (isPending) return <Loading />;
  if (error && !(isGone && subscription)) return <LoadError error={error} retry={refetch} />;
  const { latest, item_count: items, waiting_count: waiting, checked_at: checked } = subscription;
  return (
    <article>
      <h2 className="text-[26px]">{subscription.title}</h2>
      <p className="mt-1.5 flex flex-wrap gap-x-3.5 text-mute">
        <span>{subscription.source === "channel" ? "Channel" : "Playlist"}</span>
        <a href={subscription.url} target="_blank" rel="noreferrer">
          Open on {subscription.site}
        </a>
      </p>
      <Settings subscription={subscription} />
      <p className="mt-4">
        {count(items, "video")}, {bytes(subscription.size_bytes)}.{" "}
        {waiting > 0 && `${waiting.toLocaleString("en")} waiting to download. `}
        {subscription.paused
          ? "Paused, so new videos are not looked for."
          : subscription.checking
            ? "Checking now."
            : checked && `Checked ${ago(checked)}.`}
      </p>
      {subscription.problem && !subscription.paused && (
        <p className="mt-2">
          <span className="problem problem-mark">The last check failed.</span> {subscription.problem} dlish
          tries again by itself. Your videos are safe.
        </p>
      )}
      {subscription.login_site && <SignIn site={subscription.login_site} />}
      {subscription.members_count > 0 && (
        <p className="mt-2">
          {count(subscription.members_count, "video")} left out, for paying members only. If you are a member,{" "}
          <Link to="/cookies" search={{ site: subscription.site }}>
            add cookies
          </Link>{" "}
          and dlish tries again.
        </p>
      )}
      <LeftOutNote leftOut={subscription.left_out} />
      {!!subscription.unclear_count && <p className="mt-2">{unclearText(subscription.unclear_count)}</p>}
      <Actions subscription={subscription} />
      <h3 className="mt-7 mb-3">Latest videos</h3>
      {latest.length ? (
        <ul className="grid gap-4">
          {latest.map((item) => (
            <li key={item.id}>
              <VideoRow item={item} isGrey={item.state !== "have"}>
                {hasEarlierCopy(item) && <EarlierCopy item={item} />}
              </VideoRow>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-mute">Nothing yet. New videos appear here once they are published.</p>
      )}
      <EndShow
        title={subscription.title}
        subscription={id}
        scope={{ subscription_ids: [id] }}
        ended={() => navigate({ to: "/subscriptions" })}
        deleted={() => navigate({ to: "/subscriptions" })}
      />
    </article>
  );
}

/** How many listed videos the settings leave out, and why. */
function LeftOutNote({ leftOut: { members, skipped, no_room: noRoom } }: { leftOut: LeftOut }) {
  return (
    <>
      {members > 0 && (
        <p className="mt-2">
          {count(members, "video")} left out, because you skip members-only ones. dlish looks now and then
          whether they are open to everyone, and downloads those that are.
        </p>
      )}
      {skipped > 0 && (
        <p className="mt-2">{count(skipped, "video")} left out, of the kinds this subscription skips.</p>
      )}
      {noRoom > 0 && (
        <p className="mt-2">{count(noRoom, "video")} left out, older than the newest ones it keeps.</p>
      )}
    </>
  );
}

function SignIn({ site }: { site: string }) {
  const retry = useSiteRetry(site);
  return (
    <div className="mt-2">
      <p>
        <span className="problem problem-mark">{siteName(site)} wants you signed in.</span> The rest waits
        until you add cookies or try again.
      </p>
      <p className="mt-2 flex flex-wrap gap-2">
        <Link to="/cookies" search={{ site }} className="btn">
          Add cookies
        </Link>
        <button
          type="button"
          className="btn btn-text"
          disabled={retry.isPending}
          onClick={() => retry.mutate()}
        >
          Try again
        </button>
      </p>
    </div>
  );
}

/**
 * Saves a change and puts the answer on screen. It sends nothing but the change: this page may be old, and
 * would bring back what someone has changed since.
 */
function useSave(subscription: Subscription) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (part: SubscriptionChange) =>
      request<Subscription>("PUT", `/subscriptions/${subscription.id}`, part),
    onSuccess: (saved) => client.setQueryData(keys.subscription(saved.id), saved),
    onError: (error, part) => {
      const isShown = part.keep || part.skip || (error instanceof ApiError && error.keep);
      if (!isShown) toastError(error);
    },
    onSettled: () => client.invalidateQueries({ queryKey: keys.subscriptions }),
  });
}

function Settings({ subscription }: { subscription: Subscription }) {
  const { data: libraries = [] } = useLibraries();
  const save = useSave(subscription);
  const often = subscription.every_hours === 1 ? "every hour" : `every ${subscription.every_hours} hours`;
  return (
    <div className="mt-4 border-y border-line py-4">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-2">
        <span>Check {often} and file new videos in</span>
        <select
          aria-label="Library for new videos"
          className="field w-auto max-w-full"
          value={subscription.library_id}
          disabled={save.isPending}
          onChange={(event) => save.mutate({ library_id: Number(event.target.value) })}
        >
          {!subscription.library_id && <option value={0}>Choose a library</option>}
          {libraries.map((library) => (
            <option key={library.id} value={library.id}>
              {library.name}
            </option>
          ))}
        </select>
        <span>at</span>
        <select
          aria-label="Quality of new videos"
          className="field w-auto max-w-full"
          value={subscription.profile_id}
          disabled={save.isPending || !subscription.library_id}
          onChange={(event) => save.mutate({ profile_id: Number(event.target.value) })}
        >
          <QualityOptions libraryID={subscription.library_id} />
        </select>
      </div>
      <Keeping subscription={subscription} save={save.mutateAsync} />
      <p className="mt-2 text-[13px] text-mute">
        A new library or quality is for new videos. Those already filed stay where they are.
      </p>
    </div>
  );
}

function Actions({ subscription }: { subscription: Subscription }) {
  const { id, title, paused, checking, watch } = subscription;
  const client = useQueryClient();
  const save = useSave(subscription);
  const check = useMutation({
    mutationFn: () => request<Subscription>("POST", `/subscriptions/${id}/check`),
    onSuccess: () => toast(`Checking ${title} for new videos.`),
    onError: toastError,
    onSettled: () => client.invalidateQueries({ queryKey: keys.subscriptions }),
  });
  const resume = useRef<HTMLButtonElement>(null);
  // Going on can delete at once what became too much meanwhile. The server asks first.
  // The button is back only after a change is on screen.
  const focusButton = () => setTimeout(() => resume.current?.focus());
  const doomed = paused && save.error instanceof ApiError ? save.error.keep : undefined;
  if (doomed)
    return (
      <div className="mt-4 bg-panel p-4.5">
        <KeepQuestion
          comes={doomed}
          verb="resume"
          safeText="Stay paused"
          isBusy={save.isPending}
          agree={() =>
            save.mutate(
              { paused: false, agreed: doomed.videos.map((video) => video.item_id) },
              { onSuccess: focusButton },
            )
          }
          refuse={() => {
            save.reset();
            focusButton();
          }}
        />
      </div>
    );
  return (
    <div className="mt-4 flex flex-wrap gap-2">
      {watch && (
        <Link to="/watch/show" search={{ library: watch.library_id, key: watch.key }} className="btn">
          Watch the show
        </Link>
      )}
      {!paused && (
        <button
          type="button"
          className="btn btn-go"
          disabled={check.isPending || checking}
          onClick={() => check.mutate()}
        >
          {checking ? "Checking" : "Check now"}
        </button>
      )}
      <button
        ref={resume}
        type="button"
        className={`btn ${paused ? "btn-go" : ""}`}
        disabled={save.isPending}
        onClick={() => save.mutate({ paused: !paused })}
      >
        {paused ? "Resume" : "Pause"}
      </button>
      <GetSubtitles of={{ subscription: id, library: subscription.library_id }} />
    </div>
  );
}
