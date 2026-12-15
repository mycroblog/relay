// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import { api, ok, type Settings } from "../api";
import { useI18n } from "../i18n";
import { ErrorText, Facts, Field, Form, Section, Show, useAct, useLoad } from "../ui";
import { ConditionFields, conditionOf, useDraft } from "./condition";

const MiB = 1 << 20;

export function SettingsPage() {
  const { t } = useI18n();
  const settings = useLoad(() => ok(api.GET("/settings")));
  return (
    <main>
      <h1>{t.settings.title}</h1>
      <Show of={settings}>{(s) => <SettingsForm s={s} />}</Show>
      <Keys />
    </main>
  );
}

function SettingsForm({ s }: { s: Settings }) {
  const { t } = useI18n();
  const [v, setV] = useState(s);
  const [hours, setHours] = useState(String(s.retention_seconds / 3600));
  const [attributeHours, setAttributeHours] = useState(String(s.attribute_retention_seconds / 3600));
  const [limit, setLimit] = useState(String(s.log_limit / MiB));
  const [condition, setCondition] = useDraft(s.condition);
  const save = () =>
    ok(
      api.PUT("/settings", {
        body: {
          ...v,
          condition: conditionOf(condition),
          retention_seconds: Math.round(Number(hours) * 3600),
          attribute_retention_seconds: Math.round(Number(attributeHours) * 3600),
          log_limit: Math.round(Number(limit) * MiB),
        },
      }),
    );
  return (
    <Form submit={t.common.save} done={t.common.saved} onSubmit={save}>
      <Section title={t.settings.joining}>
        <Field label={t.settings.joinMode}>
          {(p) => (
            <select {...p} value={v.join_mode} onChange={(e) => setV({ ...v, join_mode: e.target.value as Settings["join_mode"] })}>
              <option value="approval">{t.settings.approval}</option>
              <option value="open">{t.settings.open}</option>
            </select>
          )}
        </Field>
        <Field label={t.settings.displayName}>
          {(p) => <input {...p} value={v.display_name} onChange={(e) => setV({ ...v, display_name: e.target.value })} />}
        </Field>
        <Field label={t.settings.summary} help={t.settings.summaryHelp}>
          {(p) => <textarea {...p} rows={4} value={v.summary} onChange={(e) => setV({ ...v, summary: e.target.value })} />}
        </Field>
      </Section>
      <Section title={t.settings.condition} help={t.settings.conditionHelp}>
        <ConditionFields value={condition} onChange={setCondition} />
      </Section>
      <Section title={t.settings.keeping}>
        <Field label={t.settings.retention} help={t.settings.retentionHelp}>
          {(p) => <input {...p} type="number" required min={1} step="any" value={hours} onChange={(e) => setHours(e.target.value)} />}
        </Field>
        <Field label={t.settings.attributes}>
          {(p) => <input {...p} type="number" required min={1} step="any" value={attributeHours} onChange={(e) => setAttributeHours(e.target.value)} />}
        </Field>
        <Field label={t.settings.logLimit} help={t.settings.logLimitHelp}>
          {(p) => <input {...p} type="number" required min={0} step="any" value={limit} onChange={(e) => setLimit(e.target.value)} />}
        </Field>
      </Section>
      <Section title={t.settings.performance}>
        <Field label={t.settings.width} help={t.settings.widthHelp}>
          {(p) => <input {...p} type="number" required min={1} value={v.width} onChange={(e) => setV({ ...v, width: e.target.valueAsNumber || 1 })} />}
        </Field>
      </Section>
    </Form>
  );
}

function Keys() {
  const { t } = useI18n();
  const keys = useLoad(() => ok(api.GET("/keys")));
  const act = useAct();
  const end = async () => keys.set(await ok(api.POST("/keys/end-rotation")));
  return (
    <Section title={t.settings.keys}>
      <Show of={keys}>
        {(k) => (
          <>
            <Facts
              of={[
                [t.settings.currentKey, <code key="c">{k.current}</code>],
                ...(k.previous
                  ? ([
                      [t.settings.previousKey, <code key="p">{k.previous}</code>],
                      [t.settings.pending, k.pending.join(", ") || t.common.none],
                    ] as [string, React.ReactNode][])
                  : []),
              ]}
            />
            {k.previous ? (
              <button type="button" className="danger" disabled={act.busy} onClick={() => window.confirm(t.settings.confirmEnd) && void act.run(end)}>
                {t.settings.endRotation}
              </button>
            ) : (
              <p className="quiet">{t.settings.noRotation}</p>
            )}
            <ErrorText error={act.error} />
          </>
        )}
      </Show>
    </Section>
  );
}
