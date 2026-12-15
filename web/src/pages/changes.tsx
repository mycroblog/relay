// SPDX-License-Identifier: AGPL-3.0-only
import { useEffect, useState } from "react";
import { api, ok, type Schemas } from "../api";
import { useI18n } from "../i18n";
import { go } from "../router";
import { ErrorText, Field, Form, Show, Table, useAct, useLoad } from "../ui";

const page = (target: string, cursor?: string) =>
  ok(api.GET("/changes", { params: { query: { limit: 50, target: target || undefined, cursor } } }));

export function Changes({ target }: { target: string }) {
  const { t } = useI18n();
  const first = useLoad(() => page(target), target);
  const [draft, setDraft] = useState(target);
  useEffect(() => setDraft(target), [target]);
  return (
    <main>
      <h1>{t.changes.title}</h1>
      <p>{t.changes.help}</p>
      <Form
        submit={t.changes.filter}
        onSubmit={async () => {
          const d = draft.trim().toLowerCase();
          go(d ? `/changes/${encodeURIComponent(d)}` : "/changes");
        }}
      >
        <Field label={t.changes.target}>{(p) => <input {...p} spellCheck={false} autoCapitalize="none" value={draft} onChange={(e) => setDraft(e.target.value)} />}</Field>
      </Form>
      <Show of={first}>{(f) => <List key={target} target={target} first={f} />}</Show>
    </main>
  );
}

function List({ target, first }: { target: string; first: Schemas["ChangePage"] }) {
  const { t, time } = useI18n();
  const [older, setOlder] = useState<Schemas["ChangePage"][]>([]);
  const act = useAct();
  const pages = [first, ...older];
  const next = pages[pages.length - 1]?.next;
  const changes = pages.flatMap((p) => p.changes);
  if (changes.length === 0) return <p className="quiet">{t.common.none}</p>;
  return (
    <>
      <Table head={[t.changes.when, t.changes.who, t.changes.what, t.changes.on, t.changes.details]}>
        {changes.map((c) => (
          <tr key={`${c.module}/${c.id}`}>
            <td>{time(c.at)}</td>
            <td>
              {t.changes.kinds[c.who.kind]}
              {c.who.kind !== "server" && `: ${c.who.name || c.who.id}`}
            </td>
            <td>{t.changes.actions[c.action] ?? c.action}</td>
            <td>{c.target || "—"}</td>
            <td>
              {(c.before !== undefined || c.after !== undefined) && (
                <details>
                  <summary>{t.changes.details}</summary>
                  <Value name={t.changes.before} value={c.before} />
                  <Value name={t.changes.after} value={c.after} />
                </details>
              )}
            </td>
          </tr>
        ))}
      </Table>
      <ErrorText error={act.error} />
      {next && (
        <button
          type="button"
          disabled={act.busy}
          onClick={() =>
            void act.run(async () => {
              const p = await page(target, next);
              setOlder((o) => [...o, p]);
            })
          }
        >
          {t.changes.more}
        </button>
      )}
    </>
  );
}

function Value({ name, value }: { name: string; value: unknown }) {
  return (
    <>
      <strong>{name}</strong>
      <pre>{value === undefined || value === null ? "—" : JSON.stringify(value, null, 2)}</pre>
    </>
  );
}
