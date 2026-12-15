// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import { api, createPasskey, type Me, ok, type Schemas } from "../api";
import { useI18n } from "../i18n";
import { Copy, ErrorText, Field, Form, Section, Show, Table, useAct, useLoad } from "../ui";
import { linkOIDC } from "./login";

export function Operators({ me }: { me: Me }) {
  const { t } = useI18n();
  const operators = useLoad(() => ok(api.GET("/operators")));
  const act = useAct();
  const remove = async (id: string) => {
    await ok(api.DELETE("/operators/{id}", { params: { path: { id } } }));
    await operators.reload();
  };
  return (
    <main>
      <h1>{t.operators.title}</h1>
      <ErrorText error={act.error} />
      <Show of={operators}>
        {(list) => (
          <>
            <Table head={[t.common.name, t.common.actions]}>
              {list.map((o) => (
                <tr key={o.id}>
                  <td>
                    {o.name}
                    {o.id === me.id && ` (${t.operators.you})`}
                  </td>
                  <td>
                    {list.length > 1 && (
                      <button
                        type="button"
                        className="danger"
                        disabled={act.busy}
                        onClick={() => window.confirm(t.operators.confirm(o.name)) && void act.run(() => remove(o.id))}
                      >
                        {t.common.remove}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </Table>
            <Invite />
            <Tokens names={new Map(list.map((o) => [o.id, o.name]))} />
          </>
        )}
      </Show>
    </main>
  );
}

function Invite() {
  const { t, time } = useI18n();
  const [name, setName] = useState("");
  const [link, setLink] = useState<Schemas["Invitation"]>();
  return (
    <Section title={t.operators.invite}>
      <Form
        submit={t.operators.inviteButton}
        onSubmit={async () => {
          setLink(await ok(api.POST("/invitations", { body: { name } })));
          setName("");
        }}
      >
        <Field label={t.common.name}>{(p) => <input {...p} required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
      </Form>
      {link && (
        <div role="status">
          <p>
            {t.operators.inviteHelp} {time(link.expires)}
          </p>
          <Copy text={link.url} />
        </div>
      )}
    </Section>
  );
}

function Tokens({ names }: { names: Map<string, string> }) {
  const { t, time } = useI18n();
  const tokens = useLoad(() => ok(api.GET("/tokens")));
  const [name, setName] = useState("");
  const [write, setWrite] = useState(false);
  const [days, setDays] = useState("90");
  const [issued, setIssued] = useState<string>();
  const act = useAct();
  const revoke = async (id: string) => {
    await ok(api.DELETE("/tokens/{id}", { params: { path: { id } } }));
    await tokens.reload();
  };
  return (
    <Section title={t.operators.tokens} help={t.operators.tokensHelp}>
      <ErrorText error={act.error} />
      <Show of={tokens}>
        {(list) =>
          list.length === 0 ? (
            <p className="quiet">{t.common.none}</p>
          ) : (
            <Table head={[t.common.name, t.operators.access, t.operators.owner, t.common.used, t.common.expires, t.common.actions]}>
              {list.map((k) => (
                <tr key={k.id}>
                  <td>{k.name}</td>
                  <td>{k.write ? t.operators.write : t.operators.read}</td>
                  <td>{names.get(k.operator) ?? k.operator}</td>
                  <td>{time(k.used)}</td>
                  <td>{time(k.expires)}</td>
                  <td>
                    <button
                      type="button"
                      className="danger"
                      disabled={act.busy}
                      onClick={() => window.confirm(t.operators.confirmRevoke(k.name)) && void act.run(() => revoke(k.id))}
                    >
                      {t.operators.revoke}
                    </button>
                  </td>
                </tr>
              ))}
            </Table>
          )
        }
      </Show>
      <Form
        submit={t.operators.issue}
        onSubmit={async () => {
          const v = await ok(api.POST("/tokens", { body: { name, write, days: Number(days) } }));
          setIssued(v.token);
          setName("");
          await tokens.reload();
        }}
      >
        <Field label={t.common.name}>{(p) => <input {...p} required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        <Field label={t.operators.days}>
          {(p) => <input {...p} type="number" required min={1} max={365} step={1} value={days} onChange={(e) => setDays(e.target.value)} />}
        </Field>
        <Field label={t.operators.access}>
          {(p) => (
            <select {...p} value={write ? "write" : "read"} onChange={(e) => setWrite(e.target.value === "write")}>
              <option value="read">{t.operators.read}</option>
              <option value="write">{t.operators.write}</option>
            </select>
          )}
        </Field>
      </Form>
      {issued && (
        <div role="status">
          <p>{t.operators.shown}</p>
          <Copy text={issued} />
        </div>
      )}
    </Section>
  );
}

export function Account({ me }: { me: Me }) {
  const { t, time } = useI18n();
  const passkeys = useLoad(() => ok(api.GET("/passkeys")));
  const identities = useLoad(() => ok(api.GET("/identities")));
  const [name, setName] = useState("");
  const act = useAct();
  const add = async () => {
    const options = await ok(api.POST("/passkeys/begin", { body: { name } }));
    await ok(api.POST("/passkeys/finish", { body: await createPasskey(options) }));
    setName("");
    await passkeys.reload();
  };
  const ask = (f: () => Promise<unknown>) => window.confirm(t.account.confirm) && void act.run(f);
  return (
    <main>
      <h1>{t.account.title}</h1>
      <p>{me.name}</p>
      <ErrorText error={act.error} />
      <Section title={t.account.passkeys}>
        <Show of={passkeys}>
          {(list) => (
            <Table head={[t.common.name, t.common.created, t.common.used, t.common.actions]}>
              {list.map((k) => (
                <tr key={k.id}>
                  <td>{k.name || "—"}</td>
                  <td>{time(k.created)}</td>
                  <td>{time(k.used)}</td>
                  <td>
                    <button
                      type="button"
                      className="danger"
                      disabled={act.busy}
                      onClick={() =>
                        ask(async () => {
                          await ok(api.DELETE("/passkeys/{id}", { params: { path: { id: k.id } } }));
                          await passkeys.reload();
                        })
                      }
                    >
                      {t.common.remove}
                    </button>
                  </td>
                </tr>
              ))}
            </Table>
          )}
        </Show>
        <Form submit={t.account.addPasskey} onSubmit={add}>
          <Field label={t.enroll.passkeyName}>{(p) => <input {...p} maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        </Form>
      </Section>
      {(me.oidc || (identities.data?.length ?? 0) > 0) && (
        <Section title={t.account.identities}>
          <Show of={identities}>
            {(list) => (
              <Table head={[t.account.issuer, t.account.subject, t.common.actions]}>
                {list.map((i) => (
                  <tr key={`${i.issuer} ${i.subject}`}>
                    <td>{i.issuer}</td>
                    <td>{i.subject}</td>
                    <td>
                      <button
                        type="button"
                        className="danger"
                        disabled={act.busy}
                        onClick={() =>
                          ask(async () => {
                            await ok(api.POST("/identities/remove", { body: i }));
                            await identities.reload();
                          })
                        }
                      >
                        {t.common.remove}
                      </button>
                    </td>
                  </tr>
                ))}
              </Table>
            )}
          </Show>
          {me.oidc && (
            <button type="button" disabled={act.busy} onClick={() => void act.run(linkOIDC)}>
              {t.account.link}
            </button>
          )}
        </Section>
      )}
    </main>
  );
}
