// SPDX-License-Identifier: AGPL-3.0-only
import { type AnchorHTMLAttributes, type MouseEvent, useSyncExternalStore } from "react";

// The screen's pages live under /admin, which the relay answers with the screen itself.
const base = "/admin";

const listeners = new Set<() => void>();
const changed = () => listeners.forEach((f) => f());
window.addEventListener("popstate", changed);

function subscribe(f: () => void) {
  listeners.add(f);
  return () => listeners.delete(f);
}

/** The path of the page under /admin, such as /participants/a.example. */
export function usePath(): string {
  const p = useSyncExternalStore(subscribe, () => window.location.pathname);
  return p.slice(base.length).replace(/\/+$/, "") || "/";
}

/** Goes to a page; with replace, the page shown now leaves the browser's history. */
export function go(to: string, replace = false) {
  window.history[replace ? "replaceState" : "pushState"](null, "", base + to);
  window.scrollTo(0, 0);
  changed();
}

export function Link({ to, ...rest }: { to: string } & Omit<AnchorHTMLAttributes<HTMLAnchorElement>, "href">) {
  const click = (e: MouseEvent) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    go(to);
  };
  return <a {...rest} href={base + to} onClick={click} />;
}
