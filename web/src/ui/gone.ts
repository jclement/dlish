// What a page does when the thing it shows is deleted, here or elsewhere.
import { useEffect, useRef } from "react";
import { ApiError } from "../api/client";

/**
 * Leaves the page once what it showed no longer exists, and is true from then on. The live update that something
 * was deleted can come before the answer to the request that deleted it, so until the page has gone it should
 * go on showing what it knows, not an error. A page that never had anything to show stays and says so.
 */
export function useLeaveWhenGone(query: { data: unknown; error: Error | null }, leave: () => void): boolean {
  const isGone =
    query.data !== undefined && query.error instanceof ApiError && query.error.code === "NOT_FOUND";
  const latest = useRef(leave);
  latest.current = leave;
  useEffect(() => {
    if (isGone) latest.current();
  }, [isGone]);
  return isGone;
}
