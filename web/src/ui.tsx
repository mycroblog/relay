// SPDX-License-Identifier: AGPL-3.0-only
import { type FormEvent, type ReactNode, useCallback, useEffect, useId, useRef, useState } from "react";
import { ApiError } from "./api";
import { useI18n } from "./i18n";

const codeOf = (e: unknown) => {
  if (e instanceof ApiError) return e;
  console.error(e);
  return new ApiError("failure");
};

export interface Loaded<T> {
  data: T | undefined;
  error: ApiError | undefined;
  reload: () => Promise<void>;
  set: (v: T) => void;
}

/** Loads data when key changes, and again every `every` milliseconds while the page is visible. */
export function useLoad<T>(load: () => Promise<T>, key = "", every = 0): Loaded<T> {
  const [state, setState] = useState<{ key: string; data?: T; error?: ApiError }>({ key });
  const loader = useRef(load);
  loader.current = load;
  const turn = useRef(0);
  const reload = useCallback(async () => {
    // Only the last load counts: an older answer that comes later is dropped.
    const mine = ++turn.current;
    try {
      const data = await loader.current();
      if (mine === turn.current) setState({ key, data });
    } catch (e) {
      const error = codeOf(e);
      if (mine === turn.current) setState((s) => ({ key, data: s.key === key ? s.data : undefined, error }));
    }
  }, [key]);
  useEffect(() => {
    void reload();
    if (!every) return;
    const id = setInterval(() => {
      if (!document.hidden) void reload();
    }, every);
    return () => clearInterval(id);
  }, [reload, every]);
  const set = useCallback(
    (data: T) => {
      turn.current++;
      setState({ key, data });
    },
    [key],
  );
  const current = state.key === key ? state : { key };
  return { data: current.data, error: current.error, reload, set };
}

/** Runs an operation: busy while it runs, with its error after. */
export function useAct() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError>();
  const run = useCallback(async (f: () => Promise<unknown>) => {
    setBusy(true);
    setError(undefined);
    try {
      await f();
      return true;
    } catch (e) {
      setError(codeOf(e));
      return false;
    } finally {
      setBusy(false);
    }
  }, []);
  return { busy, error, run };
}

export function ErrorText({ error }: { error: ApiError | undefined }) {
  const i = useI18n();
  if (!error) return null;
  return (
    <p className="error" role="alert">
      {i.error(error.code)}
      {error.code === "invalid" && error.message !== error.code ? ` (${error.message})` : ""}
    </p>
  );
}

/** Shows what was loaded, or that it is loading or failed. */
export function Show<T>({ of, children }: { of: Loaded<T>; children: (data: T) => ReactNode }) {
  const { t } = useI18n();
  return (
    <>
      {of.error && (
        <div className="row">
          <ErrorText error={of.error} />
          <button type="button" onClick={() => void of.reload()}>
            {t.common.retry}
          </button>
        </div>
      )}
      {of.data !== undefined ? children(of.data) : !of.error && <p className="quiet">{t.common.loading}</p>}
    </>
  );
}

export function Section({ title, help, children }: { title: string; help?: string; children: ReactNode }) {
  return (
    <section>
      <h2>{title}</h2>
      {help && <p className="quiet">{help}</p>}
      {children}
    </section>
  );
}

/** A labelled input, with what explains it. */
export function Field({ label, help, children }: { label: string; help?: string; children: (p: { id: string; "aria-describedby"?: string }) => ReactNode }) {
  const id = useId();
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children({ id, "aria-describedby": help ? `${id}-help` : undefined })}
      {help && (
        <small id={`${id}-help`} className="quiet">
          {help}
        </small>
      )}
    </div>
  );
}

export function Check({ label, checked, onChange }: { label: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="check">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      {label}
    </label>
  );
}

/** A form that runs an operation, and tells its error or that it is done. */
export function Form({ submit, onSubmit, done, children }: { submit: string; onSubmit: () => Promise<unknown>; done?: string; children: ReactNode }) {
  const act = useAct();
  const [finished, setFinished] = useState(false);
  const send = async (e: FormEvent) => {
    e.preventDefault();
    setFinished(false);
    setFinished(await act.run(onSubmit));
  };
  return (
    <form onSubmit={(e) => void send(e)} onChange={() => setFinished(false)}>
      {children}
      <ErrorText error={act.error} />
      <div className="row">
        <button type="submit" className="primary" disabled={act.busy}>
          {submit}
        </button>
        <span role="status">{finished ? done : ""}</span>
      </div>
    </form>
  );
}

export function Copy({ text }: { text: string }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  return (
    <div className="copy">
      <code>{text}</code>
      <button
        type="button"
        onClick={() =>
          void navigator.clipboard.writeText(text).then(
            () => setCopied(true),
            () => setCopied(false),
          )
        }
      >
        {copied ? t.common.copied : t.common.copy}
      </button>
    </div>
  );
}

export function Table({ head, children }: { head: string[]; children: ReactNode }) {
  return (
    <div className="scroll">
      <table>
        <thead>
          <tr>
            {head.map((h) => (
              <th key={h} scope="col">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

/** Names with their values. */
export function Facts({ of }: { of: [string, ReactNode][] }) {
  return (
    <dl>
      {of.map(([name, value]) => (
        <div key={name}>
          <dt>{name}</dt>
          <dd>{value}</dd>
        </div>
      ))}
    </dl>
  );
}
