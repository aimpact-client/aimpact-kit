/** The few Gmail API calls the tools need. There is deliberately none that sends. */

export interface GoogleCredentials {
  GOOGLE_CLIENT_ID: string;
  GOOGLE_CLIENT_SECRET: string;
  GOOGLE_REFRESH_TOKEN: string;
}

export interface Part {
  mimeType?: string;
  filename?: string;
  headers?: { name: string; value: string }[];
  body?: { data?: string; attachmentId?: string };
  parts?: Part[];
}

export interface Message {
  id: string;
  labelIds?: string[];
  snippet?: string;
  internalDate?: string;
  payload?: Part;
}

export interface Thread {
  id: string;
  messages: Message[];
}

/** A failure whose message helps the person or model that caused it. */
export class GmailError extends Error {}

// One Worker serves one mailbox, so its isolates can share the access token.
let access: { token: string; owner: string; expires: number } | undefined;

export class Gmail {
  constructor(private readonly credentials: GoogleCredentials) {}

  async searchThreads(query: string, limit: number, pageToken?: string) {
    const list = await this.call<{ threads?: { id: string }[]; nextPageToken?: string }>("threads", {
      q: query,
      maxResults: String(limit),
      ...(pageToken && { pageToken }),
    });
    const threads = await Promise.all(
      (list.threads ?? []).map(({ id }) =>
        this.call<Thread>(`threads/${encodeURIComponent(id)}`, {
          format: "metadata",
          metadataHeaders: ["From", "Subject"],
        }),
      ),
    );
    return { threads, nextPageToken: list.nextPageToken };
  }

  thread(id: string): Promise<Thread> {
    return this.call(`threads/${encodeURIComponent(id)}`, { format: "full" });
  }

  createDraft(threadId: string, raw: string): Promise<{ id: string }> {
    return this.call("drafts", {}, { message: { threadId, raw } });
  }

  async labels(): Promise<{ id: string; name: string }[]> {
    return (await this.call<{ labels?: { id: string; name: string }[] }>("labels", {})).labels ?? [];
  }

  modifyLabels(threadId: string, addLabelIds: string[], removeLabelIds: string[]): Promise<Thread> {
    return this.call(`threads/${encodeURIComponent(threadId)}/modify`, {}, { addLabelIds, removeLabelIds });
  }

  private async call<T>(path: string, params: Record<string, string | string[]>, body?: object): Promise<T> {
    const url = new URL(`https://gmail.googleapis.com/gmail/v1/users/me/${path}`);
    for (const [name, value] of Object.entries(params)) {
      for (const each of [value].flat()) url.searchParams.append(name, each);
    }
    const response = await fetch(url, {
      method: body ? "POST" : "GET",
      headers: { Authorization: `Bearer ${await this.accessToken()}`, "Content-Type": "application/json" },
      body: body && JSON.stringify(body),
    });
    if (response.ok) return response.json();
    if (response.status === 401) access = undefined;
    const { error } = await response.json<{ error?: { message?: string } }>().catch(() => ({ error: undefined }));
    throw new GmailError(`Gmail answered ${response.status}: ${error?.message ?? "no details"}`);
  }

  private async accessToken(): Promise<string> {
    const { GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET, GOOGLE_REFRESH_TOKEN } = this.credentials;
    if (access?.owner === GOOGLE_REFRESH_TOKEN && access.expires > Date.now()) return access.token;
    const response = await fetch("https://oauth2.googleapis.com/token", {
      method: "POST",
      body: new URLSearchParams({
        grant_type: "refresh_token",
        client_id: GOOGLE_CLIENT_ID,
        client_secret: GOOGLE_CLIENT_SECRET,
        refresh_token: GOOGLE_REFRESH_TOKEN,
      }),
    });
    if (!response.ok) {
      const { error } = await response.json<{ error?: string }>().catch(() => ({ error: undefined }));
      throw new GmailError(
        error === "invalid_grant"
          ? "The Google sign-in has expired or was revoked. Connect the mailbox again in the desktop app."
          : `Google sign-in answered ${response.status}: ${error ?? "no details"}`,
      );
    }
    const token = await response.json<{ access_token: string; expires_in: number }>();
    access = {
      token: token.access_token,
      owner: GOOGLE_REFRESH_TOKEN,
      expires: Date.now() + (token.expires_in - 60) * 1000,
    };
    return access.token;
  }
}
