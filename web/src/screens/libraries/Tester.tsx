// The link tester. Always on: it shows what every rule says about one link.
import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useEffect, useState } from "react";
import type { Item } from "../../api/gen/api";
import { readLink } from "../../lib/link";
import { FormError } from "../../ui/parts";

const EXAMPLES = 4;

/** Recent videos that went to different libraries, so that each shows a different rule at work. */
export function chooseExamples(arrived: Item[]): Item[] {
  const byLibrary = new Map<number, Item>();
  for (const item of arrived) if (!byLibrary.has(item.library_id)) byLibrary.set(item.library_id, item);
  return [...byLibrary.values()].slice(0, EXAMPLES);
}

interface TesterProps {
  url: string;
  arrived: Item[];
  children: ReactNode;
}

export function Tester({ url, arrived, children }: TesterProps) {
  const navigate = useNavigate();
  const [text, setText] = useState(url);
  const [problem, setProblem] = useState("");
  useEffect(() => setText(url), [url]);

  const test = (link: string) => navigate({ to: "/libraries", search: { test: link }, resetScroll: false });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const link = readLink(text);
    setProblem(link ? "" : "That is not a link. Copy the whole address, starting with https.");
    if (link) test(link);
  };
  const examples = chooseExamples(arrived);
  return (
    <div className="bg-panel py-5">
      <div className="wrap">
        <form
          onSubmit={submit}
          noValidate
          className="grid grid-cols-[1fr_auto] items-center gap-3 md:grid-cols-[auto_1fr_auto]"
        >
          <label htmlFor="test-link" className="col-span-full text-[17px] font-bold md:col-span-1">
            Test a link
          </label>
          <input
            id="test-link"
            type="url"
            autoComplete="off"
            className="field font-mono"
            value={text}
            onChange={(event) => setText(event.target.value)}
          />
          <button type="submit" className="btn">
            Test
          </button>
        </form>
        {examples.length > 0 && (
          <fieldset className="-mx-4 mt-2 flex items-center gap-2 overflow-x-auto px-4 py-1 md:mx-0 md:mt-3 md:flex-wrap md:px-0">
            <legend className="sr-only">Examples from your archive</legend>
            <span className="flex-none text-mute">Or try</span>
            {examples.map((item) => (
              <button
                key={item.id}
                type="button"
                aria-pressed={item.media.url === url}
                className="min-h-11 max-w-60 flex-none truncate rounded-[2px] border border-field bg-bg px-3.5 aria-pressed:bg-ink aria-pressed:font-[650] aria-pressed:text-bg"
                onClick={() => test(item.media.url)}
              >
                {item.media.title}
              </button>
            ))}
          </fieldset>
        )}
        <FormError error={problem} />
        <div role="status" className="mt-3 empty:hidden">
          {children}
        </div>
      </div>
    </div>
  );
}
