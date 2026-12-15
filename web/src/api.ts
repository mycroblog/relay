// SPDX-License-Identifier: AGPL-3.0-only
import createClient from "openapi-fetch";
import type { components, paths } from "./api.gen";

export type Schemas = components["schemas"];
export type Me = Schemas["Me"];
export type Participant = Schemas["Participant"];
export type ParticipantDetail = Schemas["ParticipantDetail"];
export type Condition = Schemas["Condition"];
export type Settings = Schemas["Settings"];

export const api = createClient<paths>({ baseUrl: "/admin/api", credentials: "same-origin" });

/** An answer of the admin API that is an error, by its code. */
export class ApiError extends Error {
  constructor(
    readonly code: string,
    message?: string,
  ) {
    super(message ?? code);
  }
}

let onUnauthenticated = () => {};

/** Calls f when an answer says that the session ended. */
export function whenUnauthenticated(f: () => void) {
  onUnauthenticated = f;
}

/** Gives the data of an answer, or throws its error. */
export async function ok<T>(answer: Promise<{ data?: T; error?: unknown; response: Response }>): Promise<T> {
  let a;
  try {
    a = await answer;
  } catch {
    throw new ApiError("network");
  }
  if (a.response.ok) return a.data as T;
  const e = a.error as Partial<Schemas["Error"]> | undefined;
  const code = typeof e === "object" && e?.error ? e.error : "failure";
  if (code === "unauthenticated") onUnauthenticated();
  throw new ApiError(code, typeof e === "object" ? e?.message : undefined);
}

/** Registers a passkey with the options of the relay. */
export async function createPasskey(options: Record<string, unknown>): Promise<Record<string, unknown>> {
  return ceremony(async () => {
    const publicKey = PublicKeyCredential.parseCreationOptionsFromJSON(
      options.publicKey as PublicKeyCredentialCreationOptionsJSON,
    );
    return navigator.credentials.create({ publicKey });
  });
}

/** Answers a login with a passkey. */
export async function getPasskey(options: Record<string, unknown>): Promise<Record<string, unknown>> {
  return ceremony(async () => {
    const publicKey = PublicKeyCredential.parseRequestOptionsFromJSON(
      options.publicKey as PublicKeyCredentialRequestOptionsJSON,
    );
    return navigator.credentials.get({ publicKey });
  });
}

async function ceremony(f: () => Promise<Credential | null>): Promise<Record<string, unknown>> {
  if (typeof PublicKeyCredential === "undefined" || !("parseCreationOptionsFromJSON" in PublicKeyCredential)) {
    throw new ApiError("no_passkeys");
  }
  try {
    const c = await f();
    if (!(c instanceof PublicKeyCredential)) throw new ApiError("passkey_cancelled");
    return c.toJSON() as Record<string, unknown>;
  } catch (e) {
    if (e instanceof DOMException) throw new ApiError("passkey_cancelled");
    throw e;
  }
}
