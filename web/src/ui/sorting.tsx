import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { request } from "../api/client";
import type { DeleteScope, SortRequest, VideoGroup, VideoGroups, WatchCard } from "../api/gen/api";
import { type CardSearch, watchKey } from "../api/watch";
import { toast, toastError } from "./messages";
import { Loading } from "./parts";

export const useGroups = (library?: number) =>
  useQuery({
    queryKey: [...watchKey, "groups", library],
    queryFn: () => request<VideoGroups>("GET", library ? `/groups?library=${library}` : "/groups"),
  });

export function useSort(done?: () => void) {
  const client = useQueryClient();
  const refresh = () => client.invalidateQueries({ queryKey: watchKey });
  const change = useMutation({
    mutationFn: (body: SortRequest) => request<SortRequest>("PUT", "/watch/sort", body),
    onSettled: () => {
      void refresh();
    },
    onError: (error) => {
      done?.();
      toastError(error);
    },
  });
  function apply(body: SortRequest) {
    change.mutate(body, {
      onSuccess: (undo) => {
        done?.();
        const message =
          body.archived !== undefined
            ? body.archived
              ? "Archived."
              : "Brought back."
            : body.watched !== undefined
              ? body.watched
                ? "Marked as watched."
                : "Marked as not watched."
              : "Group changed.";
        toast(message, false, () => change.mutate(undo, { onSuccess: () => toast("Change undone.") }));
      },
    });
  }
  return { apply, busy: change.isPending };
}

export function WatchSwitch({
  value,
  change,
}: {
  value?: CardSearch["watched"];
  change: (v: CardSearch["watched"]) => void;
}) {
  return (
    <fieldset className="inline-flex max-w-full" aria-label="Watched status">
      {(
        [
          ["no", "Unwatched"],
          [undefined, "All"],
          ["yes", "Watched"],
        ] as const
      ).map(([v, label]) => (
        <button
          key={label}
          type="button"
          aria-pressed={value === v}
          className="btn px-3 aria-pressed:bg-ink aria-pressed:text-bg"
          onClick={() => change(v)}
        >
          {label}
        </button>
      ))}
    </fieldset>
  );
}

export function Sheet({ title, close, children }: { title: string; close: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current;
    dialog?.showModal();
    // Close before React removes the dialog, so focus returns to its opener.
    return () => dialog?.close();
  }, []);
  return (
    <dialog ref={ref} aria-label={title} className="sheet" onCancel={close}>
      <div className="grid gap-3 p-5">
        <div className="flex items-center justify-between gap-2">
          <h2 className="min-w-0 [overflow-wrap:anywhere]">{title}</h2>
          <button type="button" className="btn btn-text" onClick={close}>
            Close
          </button>
        </div>
        {children}
      </div>
    </dialog>
  );
}

export function GroupSheet({
  choose,
  close,
  create = false,
  selected,
  title,
  children,
}: {
  title?: string;
  children?: ReactNode;
  choose?: (id: number, name: string) => void;
  close: () => void;
  create?: boolean;
  selected?: number;
}) {
  const { data, error } = useGroups();
  const client = useQueryClient();
  const [editing, edit] = useState<VideoGroup>();
  const [name, setName] = useState("");
  const [deleting, setDeleting] = useState(false);
  const [adding, add] = useState(create);
  const save = useMutation({
    mutationFn: async ({
      method,
      path,
      body,
    }: {
      method: "POST" | "PUT" | "DELETE";
      path: string;
      body?: unknown;
    }) => request<VideoGroup>(method, path, body),
    onSettled: () => client.invalidateQueries({ queryKey: [...watchKey, "groups"] }),
    onSuccess: (group, { method }) => {
      if (method === "POST" && choose) {
        choose(group.id, group.name);
        return;
      }
      setDeleting(false);
      edit(undefined);
      setName("");
      add(false);
      if (create) close();
      void client.invalidateQueries({ queryKey: watchKey });
    },
  });
  const groups = data?.groups ?? [];
  const move = (index: number, delta: number) => {
    const ids = groups.map((g) => g.id);
    ids.splice(index + delta, 0, ...ids.splice(index, 1));
    save.mutate({ method: "PUT", path: "/groups/order", body: { ids } });
  };
  return (
    <Sheet
      title={
        adding
          ? "New group"
          : deleting
            ? "Delete group?"
            : editing
              ? "Rename group"
              : choose
                ? (title ?? "Group")
                : "Groups"
      }
      close={close}
    >
      {(error || save.error) && <p role="alert">{(error ?? save.error)?.message}</p>}
      {deleting && editing ? (
        <>
          <p>
            Delete <bdi>{editing.name}</bdi>?{" "}
            {editing.count === 1 ? "1 video or show" : `${editing.count} videos and shows`} on Watch will lose
            this group. Archived members will lose it too. All files stay.
          </p>
          <button type="button" className="btn" disabled={save.isPending} onClick={() => setDeleting(false)}>
            Cancel
          </button>
          <button
            type="button"
            className="btn"
            disabled={save.isPending}
            onClick={() => save.mutate({ method: "DELETE", path: `/groups/${editing.id}` })}
          >
            Yes, delete group
          </button>
        </>
      ) : adding || editing ? (
        <form
          className="grid gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            save.mutate({
              method: editing ? "PUT" : "POST",
              path: editing ? `/groups/${editing.id}` : "/groups",
              body: { name },
            });
          }}
        >
          <label>
            Group name
            <input
              className="field mt-1 w-full"
              dir="auto"
              required
              maxLength={60}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          <p>Groups organize Watch. Use Move to change folders on disk.</p>
          <button className="btn btn-go" disabled={!name.trim() || save.isPending} type="submit">
            {editing ? "Save" : "Create group"}
          </button>
          {editing && (
            <>
              <p>Deleting a group keeps all its videos and shows.</p>
              <button
                type="button"
                className="btn"
                disabled={save.isPending}
                onClick={() => setDeleting(true)}
              >
                Delete group
              </button>
            </>
          )}
        </form>
      ) : (
        <>
          {!data && !error && <Loading />}
          {groups.map((g, i) => (
            <div className="flex min-w-0 items-center gap-1" key={g.id}>
              <button
                type="button"
                disabled={save.isPending}
                className="btn min-w-0 flex-1 py-2 [overflow-wrap:anywhere] aria-pressed:bg-ink aria-pressed:text-bg"
                aria-pressed={choose ? selected === g.id : undefined}
                onClick={() => {
                  if (choose) choose(g.id, g.name);
                  else {
                    edit(g);
                    setName(g.name);
                  }
                }}
              >
                <bdi>{g.name}</bdi>
              </button>
              {!choose &&
                ([-1, 1] as const).map((d) => (
                  <button
                    type="button"
                    className="btn-icon"
                    key={d}
                    disabled={!groups[i + d] || save.isPending}
                    aria-label={`Move ${g.name} ${d < 0 ? "up" : "down"}`}
                    onClick={() => move(i, d)}
                  >
                    {d < 0 ? "↑" : "↓"}
                  </button>
                ))}
            </div>
          ))}
          {choose && (
            <button
              type="button"
              className="btn aria-pressed:bg-ink aria-pressed:text-bg"
              aria-pressed={selected === 0}
              onClick={() => choose(0, "")}
            >
              Not in a group
            </button>
          )}
          <button type="button" className="btn btn-go" onClick={() => add(true)}>
            New group
          </button>
          {children}
        </>
      )}
    </Sheet>
  );
}

export const cardScope = (c: WatchCard): DeleteScope =>
  c.episodes && c.show_key
    ? { shows: [{ library_id: c.library_id, key: c.show_key }] }
    : { item_ids: [c.item_id] };

export function SortActions({
  scope,
  archived,
  watched,
  group,
  done,
  insideShow = false,
  menuTitle,
}: {
  scope: DeleteScope;
  archived?: boolean;
  watched?: boolean;
  group?: number;
  done?: () => void;
  insideShow?: boolean;
  menuTitle?: string;
}) {
  const [open, setOpen] = useState(false);
  const { apply, busy } = useSort(done);
  const disabled = busy || (!scope.item_ids?.length && !scope.shows?.length);
  const marks = (
    <>
      {watched !== undefined && (
        <button
          type="button"
          className="btn"
          disabled={disabled}
          onClick={() => apply({ scope, watched: !watched })}
        >
          {watched ? "Mark as not watched" : "Mark as watched"}
        </button>
      )}
      {insideShow ? (
        <span>Archived with its show</span>
      ) : (
        <button
          type="button"
          className="btn"
          disabled={disabled}
          onClick={() => apply({ scope, archived: !archived })}
        >
          {archived ? "Bring back" : "Archive"}
        </button>
      )}
    </>
  );
  if (menuTitle !== undefined && done)
    return (
      <GroupSheet
        title={menuTitle}
        selected={group ?? 0}
        close={done}
        choose={(group_id) => apply({ scope, group_id })}
      >
        {marks}
      </GroupSheet>
    );
  return (
    <>
      <button type="button" className="btn group-action" disabled={disabled} onClick={() => setOpen(true)}>
        Group
      </button>
      {marks}
      {open && (
        <GroupSheet
          selected={group}
          close={() => setOpen(false)}
          choose={(group_id) => {
            setOpen(false);
            apply({ scope, group_id });
          }}
        />
      )}
    </>
  );
}

export function CardMenu({ card }: { card: WatchCard }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        className="btn-icon text-xl font-bold"
        type="button"
        aria-haspopup="dialog"
        aria-label={`More actions for ${card.title}`}
        onClick={() => setOpen(true)}
      >
        •••
      </button>
      {open && (
        <SortActions
          menuTitle={card.title}
          scope={cardScope(card)}
          archived={card.archived}
          insideShow={card.show_archived && !card.episodes}
          group={card.group_id}
          watched={card.watched}
          done={() => setOpen(false)}
        />
      )}
    </>
  );
}
