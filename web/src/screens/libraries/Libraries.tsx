// Libraries: where things go. The rules are read from the top with a tested link beside them, then
// the libraries themselves, then the quality choices they use.
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ApiError } from "../../api/client";
import type { Lookup } from "../../api/gen/api";
import { lookupOptions, useHome, useRules } from "../../api/queries";
import { explainLookup } from "../../lib/failures";
import { siteOf } from "../../lib/link";
import { LoadError, Loading, Tape, useTitle } from "../../ui/parts";
import { LibraryList } from "./LibraryList";
import { ProfileList } from "./ProfileList";
import { RuleList } from "./RuleList";
import { Tester } from "./Tester";

export function Libraries({ test }: { test?: string }) {
  const home = useHome();
  const rules = useRules();
  useTitle("Libraries");
  // Until someone tests a link of their own, a real recent video is already on the bench.
  const url = test ?? home.data?.arrived[0]?.media.url ?? "";
  const lookup = useQuery(lookupOptions(url));
  const tested = lookup.isError ? undefined : lookup.data;
  return (
    <>
      <div className="wrap grid gap-2 pt-5 pb-3.5 md:pt-7 md:pb-5">
        <h1>Where things go</h1>
        <p className="text-[17px]">
          Each video is checked from the top. The first rule that fits decides its library.
        </p>
      </div>
      <Tester url={url} arrived={home.data?.arrived ?? []}>
        {lookup.isFetching && !tested ? (
          <span className="text-mute">Testing. This can take a few seconds.</span>
        ) : lookup.isError ? (
          <TestProblem url={url} error={lookup.error} />
        ) : (
          tested && <Result lookup={tested} />
        )}
      </Tester>
      <div className="wrap">
        {rules.isPending ? (
          <Loading />
        ) : rules.isError ? (
          <LoadError error={rules.error} retry={rules.refetch} />
        ) : (
          <RuleList rules={rules.data} tested={tested} />
        )}
        <LibraryList />
        <ProfileList />
      </div>
    </>
  );
}

function TestProblem({ url, error }: { url: string; error: Error }) {
  const text =
    error instanceof ApiError && error.code === "LOOKUP_FAILED"
      ? explainLookup(error.errorClass, { site: siteOf(url), error: error.message }).label
      : error.message;
  return (
    <span>
      <span className="problem problem-mark">{text}.</span>{" "}
      <Link to="/add" search={{ url }} state={{ lookup: url }}>
        See why
      </Link>
    </span>
  );
}

/** The answer in one line, for a phone, where the verdicts are further down. */
function Result({ lookup }: { lookup: Lookup }) {
  const at = lookup.decision.verdicts.findIndex((verdict) => verdict.outcome === "fits");
  return (
    <span className="flex flex-wrap items-center gap-2.5 font-[650] md:hidden">
      Goes to <Tape id={lookup.decision.library_id} />{" "}
      {at < 0 ? "because no rule fits" : `because of rule ${at + 1}`}
    </span>
  );
}
