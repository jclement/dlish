// The small pieces every screen shares: tape, thumbnails, icons, fields and waiting states.
import { Link } from "@tanstack/react-router";
import { type CSSProperties, type ReactNode, useEffect, useId, useState } from "react";
import { useLibraries } from "../api/queries";
import { clock } from "../lib/format";

// ---- Tape ----

interface TapeProps {
  id: number;
  big?: boolean;
  stick?: boolean;
  /** Not a link: for rows that are themselves pressed to open. */
  plain?: boolean;
}

/** A library's name on tape. Nothing else may use tape: it is how people see where files go. */
export function Tape({ id, big = false, stick = false, plain = false }: TapeProps) {
  const name = useLibraries().data?.find((library) => library.id === id)?.name;
  if (!name) return null;
  if (plain) return <span className="tape">{name}</span>;
  return (
    // A new key replays the animation, so the tape sticks down whenever the library changes.
    <Link key={id} to="/libraries" className={`tape ${big ? "tape-big" : ""} ${stick ? "tape-stick" : ""}`}>
      {name}
    </Link>
  );
}

// ---- Thumbnails ----

interface ThumbProps {
  src: string | undefined;
  seconds?: number;
  /** How far a download is. The picture fills with colour from the left. */
  percent?: number;
  /** For something that did not arrive. */
  isGrey?: boolean;
  /** How wide it is shown, for the browser to fetch a picture no larger than that. */
  sizes?: string;
  className?: string;
}

/** A video's picture. Always beside its title, so it is hidden from screen readers. */
export function Thumb({ src, seconds, percent, isGrey, sizes, className = "" }: ThumbProps) {
  const [failed, setFailed] = useState(false);
  const isFilling = percent !== undefined;
  const image = (name: string) => (
    <img
      src={src}
      srcSet={sizes && [320, 640, 1280].map((width) => `${src}?width=${width} ${width}w`).join(", ")}
      sizes={sizes}
      alt=""
      loading="lazy"
      decoding="async"
      className={name}
      onError={() => setFailed(true)}
    />
  );
  return (
    <span
      aria-hidden="true"
      className={`thumb ${isFilling ? "thumb-filling" : ""} ${isGrey ? "thumb-grey" : ""} ${className}`}
      style={isFilling ? ({ "--done": `${percent}%` } as CSSProperties) : undefined}
    >
      {src && !failed && (
        <>
          {isFilling && image("rest")}
          {image("done")}
        </>
      )}
      {seconds ? (
        <span className="absolute right-0 bottom-0 bg-[#141413] px-1.5 py-1 text-[13px] leading-none font-semibold text-[#fff]">
          {clock(seconds)}
        </span>
      ) : null}
    </span>
  );
}

// ---- Icons ----

const ICONS = {
  up: "M10 16V4M4 10l6-6 6 6",
  down: "M10 4v12M4 10l6 6 6-6",
  edit: "M3 17l1-4L14 3l3 3L7 16z",
  close: "M4 4l12 12M16 4L4 16",
  open: "M4 7l6 6 6-6",
  tick: "M4 10.500l4 4 8-9",
};

export function Icon({ name, className = "" }: { name: keyof typeof ICONS; className?: string }) {
  return (
    <svg
      className={className}
      width="20"
      height="20"
      viewBox="0 0 20 20"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      aria-hidden="true"
    >
      <path d={ICONS[name]} />
    </svg>
  );
}

// ---- Forms ----

interface FieldProps {
  label: string;
  hint?: ReactNode;
  className?: string;
  /** Renders the control with the ids that tie it to its label and hint. */
  children: (ids: { id: string; "aria-describedby": string | undefined }) => ReactNode;
}

/** A label above its control, with an optional hint below. */
export function Field({ label, hint, className = "", children }: FieldProps) {
  const id = useId();
  return (
    <div className={className}>
      <label htmlFor={id} className="mb-1.5 block font-[650]">
        {label}
      </label>
      {children({ id, "aria-describedby": hint ? `${id}-hint` : undefined })}
      {hint && (
        <p id={`${id}-hint`} className="mt-1.5 text-[13px] text-mute">
          {hint}
        </p>
      )}
    </div>
  );
}

/** A tick box with its words beside it. */
export function Tick({
  label,
  checked,
  onChange,
}: {
  label: ReactNode;
  checked: boolean;
  onChange: (checked: boolean) => void;
}) {
  return (
    <label className="flex min-h-11 cursor-pointer items-center gap-2.5">
      <input
        type="checkbox"
        className="tick"
        checked={checked}
        onChange={(event) => onChange(event.target.checked)}
      />
      <span>{label}</span>
    </label>
  );
}

/** Why a form was not accepted. */
export function FormError({ error }: { error: Error | string | null | undefined }) {
  if (!error) return null;
  return (
    <p role="alert" className="problem problem-mark whitespace-pre-line">
      {typeof error === "string" ? error : error.message}
    </p>
  );
}

// ---- Problems, waiting and folded text ----

interface NoticeProps {
  title: string;
  children: ReactNode;
  actions?: ReactNode;
}

/** The one loud box. One cause gives one notice, however many videos it stopped. */
export function Notice({ title, children, actions }: NoticeProps) {
  return (
    <div
      role="alert"
      className="grid items-center gap-x-7 gap-y-2.5 border-2 border-bad p-4 md:grid-cols-[1fr_auto] md:px-5.5 md:py-5"
    >
      <h2 className="problem-mark">{title}</h2>
      <div className="max-w-[68ch] md:col-start-1">{children}</div>
      {actions && (
        <div className="flex flex-wrap gap-2 md:col-start-2 md:row-span-2 md:row-start-1">{actions}</div>
      )}
    </div>
  );
}

/** yt-dlp's own words, folded away. */
export function Detail({ text }: { text: string | undefined }) {
  if (!text) return null;
  return (
    <details className="border-t border-line py-3">
      <summary className="min-h-7">What yt-dlp said</summary>
      <code className="whitespace-pre-wrap">{text}</code>
    </details>
  );
}

const SLOW_MS = 400;

/** Says that something is loading, but only once that has taken long enough to notice. */
export function Loading({ children = "Loading" }: { children?: ReactNode }) {
  const [isSlow, setSlow] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setSlow(true), SLOW_MS);
    return () => clearTimeout(timer);
  }, []);
  return (
    <p role="status" className="py-10 text-mute">
      {isSlow && children}
    </p>
  );
}

/** In place of something that could not be loaded. */
export function LoadError({ error, retry }: { error: Error; retry: () => void }) {
  return (
    <div className="py-10">
      <Notice
        title="This did not load"
        actions={
          <button type="button" className="btn btn-go" onClick={retry}>
            Try again
          </button>
        }
      >
        <p>{error.message}</p>
      </Notice>
    </div>
  );
}

/** Sets the browser tab's title for as long as a screen is shown. */
export function useTitle(title: string) {
  useEffect(() => {
    document.title = title ? `${title} · dlish` : "dlish";
  }, [title]);
}
