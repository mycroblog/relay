// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import { api, ApiError, createPasskey, getPasskey, type Me, ok } from "../api";
import { useI18n } from "../i18n";
import { go, Link } from "../router";
import { Copy, ErrorText, Facts, Field, Form, Show, useAct, useLoad } from "../ui";

/** The error that a login through another site ended with. */
function ReturnedError() {
  const code = new URLSearchParams(window.location.search).get("error");
  return code ? <ErrorText error={new ApiError(code)} /> : null;
}

const methods = () => ok(api.GET("/login/methods"));

async function throughOIDC(purpose: "login" | "enroll" | "link", invitation?: string) {
  const { redirect } = await ok(api.POST("/login/oidc/begin", { body: { purpose, invitation } }));
  window.location.assign(redirect);
}

export const linkOIDC = () => throughOIDC("link");

export function Login({ onLogin }: { onLogin: (me: Me) => void }) {
  const { t } = useI18n();
  const m = useLoad(methods);
  const act = useAct();
  const passkey = async () => {
    const options = await ok(api.POST("/login/passkey/begin"));
    onLogin(await ok(api.POST("/login/passkey/finish", { body: await getPasskey(options) })));
    go("/");
  };
  return (
    <main className="narrow">
      <h1>{t.login.title}</h1>
      <p className="quiet">{m.data?.relay}</p>
      <ReturnedError />
      <ErrorText error={act.error} />
      <div className="stack">
        <button type="button" className="primary" disabled={act.busy} onClick={() => void act.run(passkey)}>
          {t.login.passkey}
        </button>
        {m.data?.oidc && (
          <button type="button" disabled={act.busy} onClick={() => void act.run(() => throughOIDC("login"))}>
            {t.login.oidc}
          </button>
        )}
      </div>
      <p>
        {t.login.other} <Link to="/server/login">{t.login.server}</Link>
      </p>
    </main>
  );
}

export function Enroll({ onLogin }: { onLogin: (me: Me) => void }) {
  const { t } = useI18n();
  // The secret is in the fragment, which browsers do not send.
  const [invitation] = useState(() => window.location.hash.slice(1));
  const info = useLoad(async () => {
    if (!invitation) return null;
    const [i, m] = await Promise.all([ok(api.POST("/enroll/info", { body: { invitation } })), methods()]);
    return { ...i, ...m };
  });
  return (
    <main className="narrow">
      <h1>{t.enroll.title}</h1>
      <Show of={info}>
        {(i) => (i ? <EnrollForm invitation={invitation} info={i} onLogin={onLogin} /> : <p className="error">{t.enroll.noLink}</p>)}
      </Show>
    </main>
  );
}

function EnrollForm({ invitation, info, onLogin }: { invitation: string; info: { name: string; relay: string; oidc: boolean }; onLogin: (me: Me) => void }) {
  const { t } = useI18n();
  const [name, setName] = useState(info.name);
  const [passkeyName, setPasskeyName] = useState("");
  const act = useAct();
  const enroll = async () => {
    const options = await ok(api.POST("/enroll/passkey/begin", { body: { invitation, name, passkey_name: passkeyName } }));
    onLogin(await ok(api.POST("/enroll/passkey/finish", { body: await createPasskey(options) })));
    go("/", true);
  };
  return (
    <>
      <p>{t.enroll.invited(info.relay)}</p>
      <Form submit={t.enroll.passkey} onSubmit={enroll}>
        <Field label={t.enroll.name}>
          {(p) => <input {...p} required maxLength={100} autoComplete="name" value={name} onChange={(e) => setName(e.target.value)} />}
        </Field>
        <Field label={t.enroll.passkeyName}>
          {(p) => <input {...p} maxLength={100} value={passkeyName} onChange={(e) => setPasskeyName(e.target.value)} />}
        </Field>
      </Form>
      {info.oidc && (
        <div className="stack">
          <ErrorText error={act.error} />
          <button type="button" disabled={act.busy} onClick={() => void act.run(() => throughOIDC("enroll", invitation))}>
            {t.enroll.oidc}
          </button>
        </div>
      )}
    </>
  );
}

export function ServerLogin({ onLogin }: { onLogin: (me: Me) => void }) {
  const { t, time } = useI18n();
  const [host, setHost] = useState("");
  const [proof, setProof] = useState<{ host: string; name: string; url: string; value: string; expires?: string }>();
  const act = useAct();
  const asked = host.trim().toLowerCase();
  const byAccount = async () => {
    const l = await ok(api.POST("/server/login", { body: { host: asked, by: "account" } }));
    if (l.redirect) window.location.assign(l.redirect);
  };
  const byDomain = async () => {
    const l = await ok(api.POST("/server/login", { body: { host: asked, by: "domain" } }));
    setProof({ host: asked, name: l.name ?? "", url: l.url ?? "", value: l.value ?? "", expires: l.expires });
  };
  const check = async (h: string) => {
    onLogin(await ok(api.POST("/server/login/domain", { body: { host: h } })));
    go("/server");
  };
  return (
    <main className="narrow">
      <h1>{t.server.title}</h1>
      <p>{t.server.help}</p>
      <ReturnedError />
      <Form submit={t.server.byAccount} onSubmit={byAccount}>
        <Field label={t.server.host}>
          {(p) => (
            <input
              {...p}
              required
              placeholder="social.example"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              inputMode="url"
              value={host}
              onChange={(e) => {
                setHost(e.target.value);
                setProof(undefined);
              }}
            />
          )}
        </Field>
      </Form>
      {!proof && (
        <div className="stack">
          <ErrorText error={act.error} />
          <button type="button" disabled={act.busy || asked === ""} onClick={() => void act.run(byDomain)}>
            {t.server.byDomain}
          </button>
        </div>
      )}
      {proof && (
        <section>
          <p>
            {t.server.publish} {time(proof.expires)}
          </p>
          <Facts
            of={[
              [t.server.value, <Copy key="v" text={proof.value} />],
              [t.server.txt, <Copy key="n" text={proof.name} />],
              [t.server.file, <Copy key="u" text={proof.url} />],
            ]}
          />
          <Form submit={t.server.check} onSubmit={() => check(proof.host)}>
            {null}
          </Form>
        </section>
      )}
      <p>
        {t.server.operator} <Link to="/login">{t.server.operatorLink}</Link>
      </p>
    </main>
  );
}
