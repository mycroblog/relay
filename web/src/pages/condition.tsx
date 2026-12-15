// SPDX-License-Identifier: AGPL-3.0-only
import { useState } from "react";
import type { Condition } from "../api";
import { useI18n } from "../i18n";
import { Check, Field } from "../ui";

const lists = ["include_tags", "exclude_tags", "include_langs", "exclude_langs"] as const;

/** A condition as it is typed. */
export interface Draft {
  include_tags: string;
  exclude_tags: string;
  include_langs: string;
  exclude_langs: string;
  reject_unlabeled: boolean;
}

export function draftOf(c: Condition): Draft {
  const text = (v: string[] | undefined) => (v ?? []).join(" ");
  return {
    include_tags: text(c.include_tags),
    exclude_tags: text(c.exclude_tags),
    include_langs: text(c.include_langs),
    exclude_langs: text(c.exclude_langs),
    reject_unlabeled: c.reject_unlabeled ?? false,
  };
}

export function conditionOf(d: Draft): Condition {
  const list = (s: string) => s.split(/[\s,、，]+/).filter((v) => v !== "");
  return {
    ...Object.fromEntries(lists.map((k) => [k, list(d[k])])),
    reject_unlabeled: d.reject_unlabeled,
  };
}

export function useDraft(c: Condition) {
  return useState<Draft>(() => draftOf(c));
}

export function ConditionFields({ value, onChange }: { value: Draft; onChange: (d: Draft) => void }) {
  const { t } = useI18n();
  const labels = {
    include_tags: t.condition.includeTags,
    exclude_tags: t.condition.excludeTags,
    include_langs: t.condition.includeLangs,
    exclude_langs: t.condition.excludeLangs,
  };
  return (
    <>
      {lists.map((k) => (
        <Field key={k} label={labels[k]} help={k.endsWith("tags") ? t.condition.tagsHelp : t.condition.langsHelp}>
          {(p) => <input {...p} spellCheck={false} autoCapitalize="none" value={value[k]} onChange={(e) => onChange({ ...value, [k]: e.target.value })} />}
        </Field>
      ))}
      <Check label={t.condition.rejectUnlabeled} checked={value.reject_unlabeled} onChange={(v) => onChange({ ...value, reject_unlabeled: v })} />
    </>
  );
}
