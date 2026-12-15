// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import { api, ok } from "../api";
import { useI18n } from "../i18n";
import { ErrorText, Field, Form, Show, Table, useAct, useLoad } from "../ui";

export function Blocks() {
  const { t, time } = useI18n();
  const blocks = useLoad(() => ok(api.GET("/blocks")));
  const [domain, setDomain] = useState("");
  const [reason, setReason] = useState("");
  const act = useAct();
  const add = async () => {
    await ok(api.PUT("/blocks/{domain}", { params: { path: { domain: domain.trim() } }, body: { reason } }));
    setDomain("");
    setReason("");
    await blocks.reload();
  };
  const remove = async (d: string) => {
    await ok(api.DELETE("/blocks/{domain}", { params: { path: { domain: d } } }));
    await blocks.reload();
  };
  return (
    <main>
      <h1>{t.blocks.title}</h1>
      <p>{t.blocks.help}</p>
      <Form submit={t.blocks.add} onSubmit={add}>
        <Field label={t.blocks.domain}>
          {(p) => (
            <input {...p} required placeholder="bad.example" spellCheck={false} autoCapitalize="none" value={domain} onChange={(e) => setDomain(e.target.value)} />
          )}
        </Field>
        <Field label={t.blocks.reason} help={t.blocks.reasonHelp}>
          {(p) => <input {...p} value={reason} onChange={(e) => setReason(e.target.value)} />}
        </Field>
      </Form>
      <ErrorText error={act.error} />
      <Show of={blocks}>
        {(list) =>
          list.length === 0 ? (
            <p className="quiet">{t.common.none}</p>
          ) : (
            <Table head={[t.blocks.domain, t.blocks.reason, t.blocks.since, t.common.actions]}>
              {list.map((b) => (
                <tr key={b.domain}>
                  <td>{b.domain}</td>
                  <td>{b.reason || "—"}</td>
                  <td>{time(b.created_at)}</td>
                  <td>
                    <button
                      type="button"
                      className="danger"
                      disabled={act.busy}
                      onClick={() => window.confirm(t.blocks.confirm(b.domain)) && void act.run(() => remove(b.domain))}
                    >
                      {t.common.remove}
                    </button>
                  </td>
                </tr>
              ))}
            </Table>
          )
        }
      </Show>
    </main>
  );
}
