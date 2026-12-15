// SPDX-License-Identifier: AGPL-3.0-only
import { createContext, type ReactNode, useContext, useEffect, useMemo, useState } from "react";
import { en } from "./texts/en";
import { ja } from "./texts/ja";

const texts = { en, ja };
export type Lang = keyof typeof texts;
export type Text = typeof en;

const key = "relay-admin-lang";

function firstLang(): Lang {
  try {
    const kept = localStorage.getItem(key);
    if (kept === "en" || kept === "ja") return kept;
  } catch {
    // Storage is off: follow the browser.
  }
  return navigator.languages.find((l) => /^(en|ja)\b/.test(l))?.startsWith("ja") ? "ja" : "en";
}

interface I18n {
  lang: Lang;
  setLang: (l: Lang) => void;
  t: Text;
  /** A time in the reader's zone, or a dash for none. */
  time: (s: string | undefined) => string;
  number: (n: number) => string;
  /** A code of the API in words; the code itself when it is not known. */
  error: (code: string) => string;
}

const Context = createContext<I18n | null>(null);

export function I18nProvider({ children }: { children: ReactNode }) {
  const [lang, setLang] = useState<Lang>(firstLang);
  useEffect(() => {
    document.documentElement.lang = lang;
    document.title = texts[lang].title;
    try {
      localStorage.setItem(key, lang);
    } catch {
      // Storage is off: the choice lasts until the page closes.
    }
  }, [lang]);
  const value = useMemo<I18n>(() => {
    const t = texts[lang];
    const date = new Intl.DateTimeFormat(lang, { dateStyle: "medium", timeStyle: "medium" });
    const number = new Intl.NumberFormat(lang);
    return {
      lang,
      setLang,
      t,
      time: (s) => (s ? date.format(new Date(s)) : "—"),
      number: (n) => number.format(n),
      error: (code) => (t.errors as Record<string, string>)[code] ?? code,
    };
  }, [lang]);
  return <Context value={value}>{children}</Context>;
}

export function useI18n(): I18n {
  const c = useContext(Context);
  if (!c) throw new Error("no I18nProvider");
  return c;
}
