// The rules as sentences, in the order they are checked, each beside what it says about the tested
// link. "Everything else" is always last, so nothing is ever without a library.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";
import { request } from "../../api/client";
import type { Lookup, Rule, Verdict } from "../../api/gen/api";
import { keys, refreshDecisions, useLibraries } from "../../api/queries";
import { moved, phrases, splitVerdict } from "../../lib/rules";
import { FolderTree } from "../../ui/FolderTree";
import { toast, toastError } from "../../ui/messages";
import { Icon, Tape } from "../../ui/parts";
import { RuleForm } from "./RuleForm";

type Direction = -1 | 1;

/** Moves a rule at once and tells the server after. Moves are sent one at a time, in order. */
function useReorder() {
  const client = useQueryClient();
  return useMutation({
    scope: { id: "rule-order" },
    mutationFn: (ids: number[]) => request<Rule[]>("PUT", "/rules/order", { ids }),
    onError: async (error: Error) => {
      toastError(error);
      await client.invalidateQueries({ queryKey: keys.rules });
    },
    onSuccess: async (rules) => {
      // Another move may be waiting, and what it shows is newer than this answer.
      if (client.isMutating({ predicate: ({ options }) => options.scope?.id === "rule-order" }) > 1) return;
      client.setQueryData(keys.rules, rules);
      await refreshDecisions(client);
    },
  });
}

const GRID = "md:grid-cols-[34px_minmax(0,1.25fr)_190px_minmax(0,1fr)_148px] md:gap-4.5";

export function RuleList({ rules, tested }: { rules: Rule[]; tested: Lookup | undefined }) {
  const client = useQueryClient();
  const reorder = useReorder();
  const [editing, setEditing] = useState<number | "new">();
  const [toFocus, setToFocus] = useState<string>();
  const section = useRef<HTMLElement>(null);
  const { data: libraries = [] } = useLibraries();
  const fallback = libraries.find((library) => library.is_default);
  const verdicts = new Map(tested?.decision.verdicts.map((verdict) => [verdict.rule_id, verdict]));

  // Focus follows a rule that moved, and comes back to where an editor was opened from.
  useEffect(() => {
    if (!toFocus) return;
    section.current?.querySelector<HTMLElement>(toFocus)?.focus();
    setToFocus(undefined);
  }, [toFocus]);

  const move = (rule: Rule, by: Direction) => {
    const ids = moved(rules, rule.id, by);
    const place = ids.indexOf(rule.id);
    client.setQueryData<Rule[]>(
      keys.rules,
      ids.map((id) => rules.find((known) => known.id === id) as Rule),
    );
    reorder.mutate(ids);
    const isAtEnd = place === (by < 0 ? 0 : ids.length - 1);
    setToFocus(`[data-move="${rule.id},${isAtEnd ? -by : by}"]`);
    toast(`Moved to ${place + 1}. New downloads follow the new order.`);
  };
  const closeForm = () => {
    setToFocus(editing === "new" ? "[data-add]" : `[data-edit="${editing}"]`);
    setEditing(undefined);
  };

  return (
    <section ref={section} aria-label="Rules">
      <div
        aria-hidden="true"
        className={`hidden pt-5.5 pb-2 text-[13px] font-semibold text-mute md:grid ${GRID}`}
      >
        <span />
        <span>Rule</span>
        <span>Library</span>
        <span>{tested && `For “${tested.media?.title ?? tested.listing?.title}”`}</span>
      </div>
      <ol className="mt-4.5 md:mt-0">
        {rules.map((rule, index) =>
          editing === rule.id ? (
            <li key={rule.id}>
              <RuleForm rule={rule} tested={tested} close={closeForm} />
            </li>
          ) : (
            <Row
              key={rule.id}
              number={index + 1}
              libraryID={rule.library_id}
              verdict={verdicts.get(rule.id)}
              controls={
                <Controls
                  rule={rule}
                  number={index + 1}
                  count={rules.length}
                  move={move}
                  edit={() => setEditing(rule.id)}
                />
              }
            >
              <Sentence rule={rule} />
              {rule.unreachable_because && (
                <span className="problem problem-mark mt-1 block text-[15px]">
                  {rule.unreachable_because}
                </span>
              )}
            </Row>
          ),
        )}
        {editing === "new" && (
          <li>
            <RuleForm tested={tested} close={closeForm} />
          </li>
        )}
        {fallback && (
          <Row libraryID={fallback.id} isLast verdict={tested && defaultVerdict(tested, fallback.id)}>
            <b>Everything else</b>
          </Row>
        )}
      </ol>
      {tested?.destination && (
        <div
          aria-live="polite"
          className="grid items-start gap-x-6 gap-y-2 pt-4.5 md:grid-cols-[auto_1fr] md:pl-13"
        >
          <h2>Lands at</h2>
          <FolderTree destination={tested.destination} />
        </div>
      )}
      <p className="pt-5.5">
        <button
          type="button"
          data-add
          className="btn"
          disabled={editing === "new"}
          onClick={() => setEditing("new")}
        >
          Add a rule
        </button>
      </p>
    </section>
  );
}

function defaultVerdict({ decision }: Lookup, libraryID: number): Verdict {
  const isUsed = !decision.verdicts.some((verdict) => verdict.outcome === "fits");
  return {
    rule_id: 0,
    library_id: libraryID,
    outcome: isUsed ? "fits" : "not_reached",
    text: isUsed ? "Fits: no rule above did." : "Not reached.",
  };
}

interface RowProps {
  number?: number;
  libraryID: number;
  verdict: Verdict | undefined;
  controls?: ReactNode;
  isLast?: boolean;
  children: ReactNode;
}

function Row({ number, libraryID, verdict, controls, isLast, children }: RowProps) {
  const fits = verdict?.outcome === "fits";
  const isPassedOver = verdict?.outcome === "not_reached";
  const [first, rest] = splitVerdict(verdict?.text ?? "");
  return (
    <li
      className={`grid grid-cols-[28px_minmax(0,1fr)_auto] items-center gap-x-2.5 gap-y-1.5 border-t border-line py-3 md:min-h-19 ${GRID} ${isLast ? "border-b" : ""} ${
        fits
          ? "relative z-[1] -mx-2 bg-panel px-2 outline-3 -outline-offset-1 outline-ink md:mx-0 md:px-0"
          : ""
      }`}
    >
      <span
        aria-hidden={!number}
        className={`self-start text-center text-[22px] leading-none font-bold font-stretch-[80%] md:self-center md:text-[26px] ${verdict && !fits ? "text-mute" : ""}`}
      >
        {number}
      </span>
      <div
        className={`col-span-2 text-[17px] leading-[1.35] md:col-span-1 md:text-[18px] ${isPassedOver ? "text-mute" : ""}`}
      >
        {children}
      </div>
      <div className="col-start-2 flex items-center gap-2.5 md:col-start-3">
        <svg
          className="flex-none"
          width="26"
          height="14"
          viewBox="0 0 26 14"
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          aria-hidden="true"
        >
          <path d="M0 7h24M18 1l6 6-6 6" />
        </svg>
        <Tape id={libraryID} />
      </div>
      {verdict && (
        <p
          className={`col-span-2 col-start-2 row-start-3 md:col-span-1 md:col-start-4 md:row-start-1 ${fits ? "text-[17px]" : ""} ${isPassedOver ? "text-mute" : ""}`}
        >
          {isPassedOver ? verdict.text : <span className="font-semibold">{first}</span>}{" "}
          {rest && !isPassedOver && <span className={fits ? "font-semibold" : ""}>{rest}</span>}
        </p>
      )}
      {controls && (
        <div className="col-start-3 row-start-2 flex justify-end md:col-start-5 md:row-start-1">
          {controls}
        </div>
      )}
    </li>
  );
}

/** "If the channel is A or B and it is longer than 40 min". */
export function Sentence({ rule }: { rule: Rule }) {
  return (
    <p>
      If{" "}
      {phrases(rule.match).map(({ words, values }, index) => (
        <Fragment key={words}>
          {index > 0 && " and "}
          {words}{" "}
          {values.map((value, at) => (
            <Fragment key={value}>
              {at > 0 && " or "}
              <b className="wrap-anywhere">{value}</b>
            </Fragment>
          ))}
        </Fragment>
      ))}
    </p>
  );
}

interface ControlsProps {
  rule: Rule;
  number: number;
  count: number;
  move: (rule: Rule, by: Direction) => void;
  edit: () => void;
}

function Controls({ rule, number, count, move, edit }: ControlsProps) {
  return (
    <>
      <button
        type="button"
        className="btn-icon"
        data-move={`${rule.id},-1`}
        aria-label={`Move rule ${number} up`}
        disabled={number === 1}
        onClick={() => move(rule, -1)}
      >
        <Icon name="up" />
      </button>
      <button
        type="button"
        className="btn-icon"
        data-move={`${rule.id},1`}
        aria-label={`Move rule ${number} down`}
        disabled={number === count}
        onClick={() => move(rule, 1)}
      >
        <Icon name="down" />
      </button>
      <button
        type="button"
        className="btn-icon"
        data-edit={rule.id}
        aria-label={`Edit rule ${number}`}
        onClick={edit}
      >
        <Icon name="edit" />
      </button>
    </>
  );
}
