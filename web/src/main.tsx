// SPDX-License-Identifier: AGPL-3.0-only
import { StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { api, ApiError, type Me, ok, whenUnauthenticated } from "./api";
import { I18nProvider, useI18n } from "./i18n";
import { Blocks } from "./pages/blocks";
import { Changes } from "./pages/changes";
import { Enroll, Login, ServerLogin } from "./pages/login";
import { Account, Operators } from "./pages/operators";
import { ParticipantPage, Participants } from "./pages/participants";
import { SettingsPage } from "./pages/settings";
import { go, Link, usePath } from "./router";
import { ErrorText } from "./ui";
import "./style.css";

function Languages() {
  const { lang, setLang } = useI18n();
  return lang === "ja" ? (
    <button type="button" className="plain" lang="en" onClick={() => setLang("en")}>
      English
    </button>
  ) : (
    <button type="button" className="plain" lang="ja" onClick={() => setLang("ja")}>
      日本語
    </button>
  );
}

function Header({ me, onLogout }: { me: Me | null; onLogout: () => void }) {
  const { t } = useI18n();
  const path = usePath();
  const pages =
    me?.kind === "operator"
      ? ([
          ["/", t.nav.participants],
          ["/blocks", t.nav.blocks],
          ["/settings", t.nav.settings],
          ["/changes", t.nav.changes],
          ["/operators", t.nav.operators],
          ["/account", t.nav.account],
        ] as const)
      : [];
  const here = (to: string) => (to === "/" ? path === "/" || path.startsWith("/participants/") : path === to || path.startsWith(`${to}/`));
  const logout = async () => {
    await ok(api.POST("/logout")).catch(() => undefined);
    onLogout();
  };
  return (
    <header>
      <nav aria-label={t.nav.main}>
        {pages.map(([to, label]) => (
          <Link key={to} to={to} aria-current={here(to) ? "page" : undefined}>
            {label}
          </Link>
        ))}
        {me?.kind === "admin" && <strong>{me.host}</strong>}
      </nav>
      <div className="row">
        <a href="/">{t.nav.publicPage}</a>
        <Languages />
        {me && (
          <button type="button" className="plain" onClick={() => void logout()}>
            {t.nav.logout}
          </button>
        )}
      </div>
    </header>
  );
}

function App() {
  const { t } = useI18n();
  const path = usePath();
  // undefined until the relay answered who is logged in.
  const [me, setMe] = useState<Me | null>();
  const [error, setError] = useState<ApiError>();
  useEffect(() => {
    whenUnauthenticated(() => setMe(null));
    ok(api.GET("/me")).then(setMe, (e: unknown) => {
      if (!(e instanceof ApiError && e.code === "unauthenticated")) setError(e instanceof ApiError ? e : new ApiError("failure"));
    });
  }, []);
  const logout = () => {
    const to = me?.kind === "admin" ? "/server/login" : "/login";
    setMe(null);
    go(to);
  };
  let page;
  if (error) {
    page = (
      <main className="narrow">
        <ErrorText error={error} />
        <button type="button" onClick={() => window.location.reload()}>
          {t.common.retry}
        </button>
      </main>
    );
  } else if (path === "/enroll") page = <Enroll onLogin={setMe} />;
  else if (me === undefined) {
    page = (
      <main className="narrow">
        <p className="quiet">{t.common.loading}</p>
      </main>
    );
  } else if (path === "/server/login") page = <ServerLogin onLogin={setMe} />;
  else if (me === null) page = path === "/server" ? <ServerLogin onLogin={setMe} /> : <Login onLogin={setMe} />;
  else if (me.kind === "admin") page = <ParticipantPage host={me.host ?? ""} operator={false} />;
  else page = <OperatorPage me={me} path={path} />;
  return (
    <>
      <Header me={me ?? null} onLogout={logout} />
      {page}
    </>
  );
}

function OperatorPage({ me, path }: { me: Me; path: string }) {
  const { t } = useI18n();
  const [, first = "", second = ""] = path.split("/");
  const rest = decodeURIComponent(second);
  useEffect(() => {
    if (path === "/login" || path === "/server") go("/", true);
  }, [path]);
  switch (first) {
    case "":
    case "login":
    case "server":
      return <Participants />;
    case "participants":
      return rest ? <ParticipantPage key={rest} host={rest} operator /> : <Participants />;
    case "blocks":
      return <Blocks />;
    case "settings":
      return <SettingsPage />;
    case "changes":
      return <Changes target={rest} />;
    case "operators":
      return <Operators me={me} />;
    case "account":
      return <Account me={me} />;
  }
  return (
    <main>
      <p>{t.common.notFound}</p>
    </main>
  );
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <I18nProvider>
      <App />
    </I18nProvider>
  </StrictMode>,
);
