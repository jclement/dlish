// The two pages shown before the app: making the only account on first run, and signing in.
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { request } from "../api/client";
import type { Session } from "../api/gen/api";
import { keys } from "../api/queries";
import { Logo } from "../ui/Frame";
import { Field, FormError, Tick, useTitle } from "../ui/parts";

export function FrontDoor({ isFirstRun }: { isFirstRun: boolean }) {
  const client = useQueryClient();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [isShown, setShown] = useState(false);
  useTitle(isFirstRun ? "Welcome" : "Sign in");

  const enter = useMutation({
    mutationFn: () => request<Session>("POST", isFirstRun ? "/setup" : "/session", { username, password }),
    onSuccess: (session) => client.setQueryData(keys.session, session),
  });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    enter.mutate();
  };
  return (
    <main className="mx-auto grid max-w-[420px] gap-6 px-4 pt-[12vh]">
      <Logo />
      <div>
        <h1>{isFirstRun ? "Choose a name and a password" : "Sign in"}</h1>
        {isFirstRun && (
          <p className="mt-3">
            This is the only account on this dlish. It keeps others on your network from adding downloads or
            using your cookies.
          </p>
        )}
      </div>
      <form className="grid gap-4" onSubmit={submit}>
        <Field label="Name">
          {(ids) => (
            <input
              {...ids}
              className="field"
              required
              autoCapitalize="none"
              autoComplete="username"
              value={username}
              onChange={(event) => setUsername(event.target.value)}
            />
          )}
        </Field>
        <Field
          label="Password"
          hint={isFirstRun ? "Keep it somewhere safe. dlish cannot send you a new one." : undefined}
        >
          {(ids) => (
            <input
              {...ids}
              className="field"
              required
              type={isShown ? "text" : "password"}
              autoComplete={isFirstRun ? "new-password" : "current-password"}
              value={password}
              onChange={(event) => setPassword(event.target.value)}
            />
          )}
        </Field>
        <Tick label="Show the password" checked={isShown} onChange={setShown} />
        <FormError error={enter.error} />
        <button type="submit" className="btn btn-go min-h-13 text-[17px]" disabled={enter.isPending}>
          {isFirstRun ? "Create the account" : "Sign in"}
        </button>
      </form>
    </main>
  );
}
