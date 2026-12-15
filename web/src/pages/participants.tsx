// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import { api, ok, type Participant, type ParticipantDetail } from "../api";
import { useI18n } from "../i18n";
import { Link } from "../router";
import { ErrorText, Facts, Form, Section, Show, Table, useAct, useLoad } from "../ui";
import { ConditionFields, conditionOf, useDraft } from "./condition";

const states = ["pending", "accepted", "rejected", "left"] as const;

function useDeliveryText() {
  const { t } = useI18n();
  return (p: { delivery: string }) => (t.delivery as Record<string, string>)[p.delivery] ?? p.delivery;
}

const software = (p: { software?: string; software_version?: string }) => [p.software, p.software_version].filter(Boolean).join(" ") || "—";

/** The operations that the participant's state allows. */
function Actions({ p, onDone }: { p: Participant; onDone: () => void }) {
  const { t } = useI18n();
  const act = useAct();
  const path = { params: { path: { host: p.host } } };
  const run = (f: () => Promise<unknown>, question?: string) => {
    if (question && !window.confirm(question)) return;
    void act.run(f).then((done) => done && onDone());
  };
  const paused = p.delivery === "paused-operator" || p.delivery === "paused-automatic";
  return (
    <div>
      <div className="row">
        {(p.approval === "pending" || p.approval === "rejected") && (
          <button type="button" className="primary" disabled={act.busy} onClick={() => run(() => ok(api.POST("/participants/{host}/approve", path)))}>
            {t.participants.approve}
          </button>
        )}
        {p.approval === "accepted" &&
          (paused ? (
            <button type="button" disabled={act.busy} onClick={() => run(() => ok(api.POST("/participants/{host}/resume", path)))}>
              {t.participants.resume}
            </button>
          ) : (
            <button type="button" disabled={act.busy} onClick={() => run(() => ok(api.POST("/participants/{host}/pause", path)))}>
              {t.participants.pause}
            </button>
          ))}
        {p.approval === "pending" && (
          <button
            type="button"
            className="danger"
            disabled={act.busy}
            onClick={() => run(() => ok(api.POST("/participants/{host}/refuse", path)), t.participants.confirmRefuse(p.host))}
          >
            {t.participants.refuse}
          </button>
        )}
        {p.approval === "accepted" && (
          <button
            type="button"
            className="danger"
            disabled={act.busy}
            onClick={() => run(() => ok(api.POST("/participants/{host}/refuse", path)), t.participants.confirmEnd(p.host))}
          >
            {t.participants.end}
          </button>
        )}
      </div>
      <ErrorText error={act.error} />
    </div>
  );
}

export function Participants() {
  const { t, time, number } = useI18n();
  const [state, setState] = useState<(typeof states)[number]>();
  const all = useLoad(() => ok(api.GET("/participants")), "", 30_000);
  const delivery = useDeliveryText();
  return (
    <main>
      <h1>{t.participants.title}</h1>
      <Show of={all}>
        {(ps) => {
          const shown = ps.filter((p) => !state || p.approval === state);
          // What waits for an operator comes first.
          shown.sort((a, b) => Number(b.approval === "pending") - Number(a.approval === "pending") || (a.host < b.host ? -1 : 1));
          return (
            <>
              <div className="tabs" role="group" aria-label={t.participants.approval}>
                <button type="button" aria-pressed={!state} onClick={() => setState(undefined)}>
                  {t.participants.all} ({number(ps.length)})
                </button>
                {states.map((s) => (
                  <button key={s} type="button" aria-pressed={state === s} onClick={() => setState(s)}>
                    {t.approval[s]} ({number(ps.filter((p) => p.approval === s).length)})
                  </button>
                ))}
              </div>
              {shown.length === 0 ? (
                <p className="quiet">{t.participants.empty}</p>
              ) : (
                <Table head={[t.participants.host, t.participants.approval, t.participants.delivery, t.participants.software, t.participants.since, t.common.actions]}>
                  {shown.map((p) => (
                    <tr key={p.host}>
                      <td>
                        <Link to={`/participants/${p.host}`}>{p.host}</Link>
                      </td>
                      <td>
                        <span className={`state ${p.approval}`}>{t.approval[p.approval]}</span>
                      </td>
                      <td>{delivery(p)}</td>
                      <td>{software(p)}</td>
                      <td>{time(p.delivering_since)}</td>
                      <td>{p.approval === "pending" && <Actions p={p} onDone={() => void all.reload()} />}</td>
                    </tr>
                  ))}
                </Table>
              )}
            </>
          );
        }}
      </Show>
    </main>
  );
}

/** One server: for the operators, and for its own administrator with operator false. */
export function ParticipantPage({ host, operator }: { host: string; operator: boolean }) {
  const { t } = useI18n();
  const detail = useLoad(() => ok(api.GET("/participants/{host}", { params: { path: { host } } })), host, 15_000);
  return (
    <main>
      {operator && (
        <p>
          <Link to="/">← {t.participant.back}</Link>
        </p>
      )}
      <h1>{host}</h1>
      <Show of={detail}>
        {(p) => (
          <>
            {operator && <Actions p={p} onDone={() => void detail.reload()} />}
            <About p={p} />
            <Delivery p={p} />
            <Section title={t.participant.condition} help={t.participant.conditionHelp}>
              <ConditionForm key={host} p={p} onSaved={() => void detail.reload()} />
            </Section>
            {operator && (
              <p>
                <Link to={`/changes/${host}`}>{t.participant.changes}</Link>
              </p>
            )}
          </>
        )}
      </Show>
    </main>
  );
}

function About({ p }: { p: ParticipantDetail }) {
  const { t, time } = useI18n();
  const delivery = useDeliveryText();
  return (
    <Section title={t.participant.about}>
      <Facts
        of={[
          [t.participants.approval, <span key="a" className={`state ${p.approval}`}>{t.approval[p.approval]}</span>],
          [t.participants.delivery, delivery(p)],
          [t.participants.software, software(p)],
          [t.participant.method, p.method === "litepub" ? "LitePub" : "Mastodon"],
          [t.participant.actor, p.actor],
          [t.participant.inbox, p.inbox],
          [t.participant.registered, time(p.created_at)],
          [t.participants.since, time(p.delivering_since)],
          ...(p.last_response_error ? ([[t.participant.responseError, p.last_response_error]] as [string, string][]) : []),
        ]}
      />
    </Section>
  );
}

function Delivery({ p }: { p: ParticipantDetail }) {
  const { t, time, number } = useI18n();
  const s = p.status;
  const reasons = t.participant.reasons;
  return (
    <Section title={t.participant.status}>
      <Facts
        of={[
          [
            t.participant.behind,
            <span key="b" title={t.participant.behindHelp}>
              {number(s.behind)}
              {s.detached && ` (${t.participant.detached})`}
            </span>,
          ],
          [t.participant.response, s.health ? <span key="h" className="bad">{t.participant.failing(number(s.health.failures))}</span> : t.participant.healthy],
          ...(s.health ? ([[t.participant.nextTry, time(s.health.next_try)]] as [string, string][]) : []),
          [t.participant.lastSuccess, time(s.last_taken)],
          [t.participant.lastFailure, s.last_failed ? `${time(s.last_failed)} (${s.last_failure ?? ""})` : "—"],
          [t.participant.group, number(s.group)],
        ]}
      />
      <p className="quiet">{t.participant.behindHelp}</p>
      <h3>{t.participant.givenUp}</h3>
      {Object.keys(s.given_up.counts).length === 0 ? (
        <p className="quiet">{t.participant.noGivenUp}</p>
      ) : (
        <>
          <Facts of={Object.entries(s.given_up.counts).map(([r, n]) => [(reasons as Record<string, string>)[r] ?? r, number(n)])} />
          <Table head={[t.participant.at, t.participant.reason, t.participant.activity, t.participant.response]}>
            {s.given_up.recent.map((g, i) => (
              <tr key={i}>
                <td>{time(g.at)}</td>
                <td>{reasons[g.reason]}</td>
                <td>{g.activity ?? "—"}</td>
                <td>{g.response ?? "—"}</td>
              </tr>
            ))}
          </Table>
        </>
      )}
    </Section>
  );
}

function ConditionForm({ p, onSaved }: { p: ParticipantDetail; onSaved: () => void }) {
  const { t } = useI18n();
  const [draft, setDraft] = useDraft(p.condition);
  const save = async () => {
    await ok(api.PUT("/participants/{host}/condition", { params: { path: { host: p.host } }, body: conditionOf(draft) }));
    onSaved();
  };
  return (
    <Form submit={t.common.save} done={t.common.saved} onSubmit={save}>
      <ConditionFields value={draft} onChange={setDraft} />
    </Form>
  );
}
