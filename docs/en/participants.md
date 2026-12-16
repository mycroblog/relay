# For servers that take part

A relay passes the public posts of the servers that take part on to each other, so that a small server sees more of the Fediverse. You register it as the administrator of your server.

## 1. Registering

Open `https://<the relay>/`: the page tells the address to register, who takes part, and whether the operator approves each server.

| Software | Where | Address |
| --- | --- | --- |
| Mastodon | Administration → Relays → Add new relay | `https://<the relay>/inbox` |
| Misskey | Control Panel → Relays → Add Relay | `https://<the relay>/inbox` |
| Akkoma | `./bin/pleroma_ctl relay follow https://<the relay>/actor` | `https://<the relay>/actor` |
| GoToSocial | Settings: Administration → Relay Subscriptions → New, to receive. Each user who wants their posts passed on adds it under User → Relay Pushes → New | `https://<the relay>/actor` |
| `my` | `my admin relay create https://<the relay>/inbox` | `https://<the relay>/inbox` |

If the relay is by approval, your server shows it as waiting until the operator approves. Posts from before you took part do not come.

## 2. Choosing what you get

As an administrator you can log in to the relay at `https://<the relay>/admin` for your own server: with your administrator's account on your server, or by showing that the domain is yours with a DNS record or a file. The relay reads only whether you are an administrator, and does not keep the access.

There you

- take only posts with certain hashtags or languages, or leave such posts out. Deletions always come. An edit comes when the post matches before or after it.
- see how the delivery to your server fares, and the last answers of your server to what failed.

## 3. Leaving

Remove or disable the relay in the same place. From then on the relay sends nothing to your server and takes nothing from it. What you got stays on your server.

## 4. What does not arrive

Posts come through between all of these, but for the case of Mastodon in secure mode below. Some other things do not, because of how the software on either side works.

| From → to | What does not arrive | Why |
| --- | --- | --- |
| **GoToSocial → Mastodon, Misskey** | **Deletions** and edits of posts | GoToSocial does not attach the author's signature, and these drop what is forwarded without one |
| Posts without a linked data signature → Misskey | Deletions, and changes of the author | The same |
| All → Misskey | Edits of posts, except polls | Misskey does not support them |
| All → GoToSocial | Deletions, and changes of the author | It drops what is forwarded |
| All → Akkoma | Edits, deletions, and changes of the author | It refuses originals that are forwarded |
| Akkoma → all | Edits, and changes of the author | Akkoma does not send them to relays |
| All → Mastodon | Who boosted, and likes of posts of other servers | Mastodon takes only the boosted post in, and records likes only of its own posts |
| **Mastodon in secure mode → a new installation of Akkoma 3.20** | **All posts** | The actor with which Akkoma fetches has no `inbox`, so Mastodon refuses it and answers `401` |
| Mastodon 4.5 and later → Misskey | Changes of the author | Misskey's JSON-LD check refuses the WebFinger context of Mastodon's actors |
| GoToSocial → all | Edits by announcing a `Create` | GoToSocial answers `404` for the URI of a `Create` |
| Unlisted posts → `my` | The posts | `my` drops what comes from a relay and is not public |
| All → all | Pinned posts | No software records a forwarded `Add` |
| All → all | Moves of accounts | Mastodon does not sign them, and the others do not send them to relays. The servers of the followers get them directly |
| All → `my` | The undoing of a boost | `my` asks the server it came from for it, and no software serves it |

Akkoma sends the deletion of its posts directly to the servers that fetched the post with a signature.

Edits of Mastodon's posts come to GoToSocial and `my` about four minutes later: these fetch the post again, and Mastodon goes on serving the old one for up to three minutes. Changes of the profiles of its users come to `my` as late.

**If it matters that a deletion reaches every server, do not count on it**, with a relay or without.

## 5. What the relay keeps of you

The relay keeps posts only to deliver them, for three days at most unless its operator set it otherwise. It has no page to read or search them. Its page tells what it keeps and for how long.

## 6. When posts stop coming

- If your server was down, what the relay still has comes by itself, in order, once it is back.
- If your server refused 50 new posts in a row, the relay stops and waits for its operator. Register the relay again, and tell the operator.
- The page for your server, at `https://<the relay>/admin`, tells what your server answered last.
