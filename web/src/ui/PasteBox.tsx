// The box a link goes into, on Home (large) and on Add.
import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, useEffect, useId, useState } from "react";
import { readLink } from "../lib/link";

const LINK_PROBLEM = "That is not a link. Copy the whole address, starting with https.";

/** Goes to the preview for a link. */
function useLookUp() {
  const navigate = useNavigate();
  return (url: string) => navigate({ to: "/add", state: { lookup: url } });
}

/** Lets someone paste a link anywhere on the page, not only into the box. */
export function usePasteAnywhere() {
  const lookUp = useLookUp();
  useEffect(() => {
    const onPaste = (event: ClipboardEvent) => {
      const target = event.target as HTMLElement | null;
      if (target?.closest("input, textarea, dialog")) return;
      const link = readLink(event.clipboardData?.getData("text") ?? "");
      if (link) lookUp(link);
    };
    document.addEventListener("paste", onPaste);
    return () => document.removeEventListener("paste", onPaste);
  });
}

export function PasteBox({
  big = false,
  url = "",
  onLookup,
}: {
  big?: boolean;
  url?: string;
  onLookup?: (link: string) => void;
}) {
  const lookUp = useLookUp();
  const id = useId();
  const [text, setText] = useState(url);
  const [problem, setProblem] = useState("");
  useEffect(() => setText(url), [url]);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const link = readLink(text);
    setProblem(link ? "" : text.trim() ? LINK_PROBLEM : "Paste a link first.");
    if (link) (onLookup ?? lookUp)(link);
    else document.getElementById(id)?.focus();
  };

  const look = big
    ? {
        form: "grid border-2 border-ink bg-bg focus-within:outline-3 focus-within:outline-offset-3 focus-within:outline-ink md:grid-cols-[1fr_auto]",
        input:
          "min-h-15 bg-transparent px-3.5 text-[19px] font-medium font-stretch-[90%] outline-0 placeholder:text-mute placeholder:opacity-100 md:min-h-18 md:px-5.5 md:text-[26px]",
        button: "btn btn-go min-h-13 rounded-none px-7.5 text-[17px] md:min-h-18",
      }
    : { form: "grid grid-cols-[1fr_auto] gap-2", input: "field font-mono", button: "btn" };

  return (
    <>
      <form className={look.form} onSubmit={submit} noValidate>
        <label className="sr-only" htmlFor={id}>
          Link to a video, playlist or channel
        </label>
        <input
          id={id}
          type="url"
          autoComplete="off"
          placeholder={big ? "Paste a video, playlist or channel link" : undefined}
          className={look.input}
          value={text}
          onChange={(event) => setText(event.target.value)}
          aria-invalid={problem !== ""}
          aria-describedby={problem ? `${id}-problem` : undefined}
        />
        <button type="submit" className={look.button}>
          Look it up
        </button>
      </form>
      {problem && (
        <p id={`${id}-problem`} role="alert" className="problem problem-mark mt-3">
          {problem}
        </p>
      )}
    </>
  );
}
