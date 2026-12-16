// SPDX-License-Identifier: AGPL-3.0-only

package infopage

import (
	"strconv"

	"github.com/mycroblog/relay/internal/app/intake"
)

// text is the page in one language.
type text struct {
	Title, Lead                                     string
	Join, JoinOpen, JoinApproval                    string
	Software, Address, ByInbox, ByActor             string
	Admins, AdminsLink                              string
	Participants, NoParticipants, Contact           string
	Kept, KeptLead, What, HowLong                   string
	Missing, MissingLead, Route, Lost, Why          string
	AkkomaNote, Operators                           string
	Keeps                                           []keeps
	Gaps                                            []gap
	day, hour                                       string
	count                                           func(n int64, unit string) string
	atMost, untilChanged, noEnd, whileParticipating string
}

// keeps is something that the relay keeps; long tells for how long under the settings.
type keeps struct {
	what string
	long func(t *text, s intake.Settings) string
}

// gap is something that does not arrive (ADR-0007 §5).
type gap struct{ Route, Lost, Why string }

func logLong(t *text, s intake.Settings) string { return t.atMost + t.duration(s.Retention) }
func seenLong(t *text, s intake.Settings) string {
	return t.atMost + t.duration(s.Retention+intake.KeepMargin)
}
func tagsLong(t *text, s intake.Settings) string { return t.atMost + t.duration(s.AttributeRetention) }
func participantLong(t *text, _ intake.Settings) string {
	return t.whileParticipating
}
func keyLong(t *text, _ intake.Settings) string    { return t.untilChanged }
func recordLong(t *text, _ intake.Settings) string { return t.noEnd }

var texts = map[string]*text{
	"en": {
		Title: "ActivityPub relay",
		Lead:  "This is an ActivityPub relay: it passes the public posts of the servers that participate on to each other.",
		Join:  "Register this relay", JoinOpen: "Any server may participate. Delivery starts once your server has received the relay's answer.",
		JoinApproval: "The operator approves each server. After you register the relay, wait for the approval.",
		Software:     "Software", Address: "Address to register", ByInbox: "Mastodon, Misskey, my", ByActor: "Akkoma, GoToSocial",
		Admins: "Administrators of a participating server can set what it receives and see how the delivery fares:", AdminsLink: "log in for your server",
		Participants: "Participating servers", NoParticipants: "None yet.", Contact: "Contact",
		Kept: "What the relay keeps", KeptLead: "The relay keeps posts only to deliver them; it has no page to read or search them.", What: "What", HowLong: "How long",
		Missing: "What does not arrive", MissingLead: "Some activities do not arrive through the relay, because of how the software on either side works.",
		Route: "From → to", Lost: "What does not arrive", Why: "Why",
		AkkomaNote: "Akkoma sends the deletion of its posts directly to the servers that fetched the post with a signature.",
		Operators:  "For the relay's operators",
		atMost:     "at most ", untilChanged: "no end set: a deletion by an account that is gone is verified with it", noEnd: "no end set",
		whileParticipating: "no end set; a server that left stays recorded as such",
		day:                "day", hour: "hour",
		count: func(n int64, unit string) string {
			if n != 1 {
				unit += "s"
			}
			return strconv.FormatInt(n, 10) + " " + unit
		},
		Keeps: []keeps{
			{"The activities received, with the text of posts, until they are delivered", logLong},
			{"A hash of each activity, post and deleted author, to pass each on only once and to keep deleted posts from coming back", seenLong},
			{"The address, hashtags and languages of posts, to filter by them (without the text)", tagsLong},
			{"The public keys of accounts and servers, to verify signatures", keyLong},
			{"The participating servers, their settings and how the delivery to them fares, with the last answers to failed deliveries", participantLong},
			{"The blocked domains, and the operations of the relay's operators and of the servers' administrators", recordLong},
		},
		Gaps: []gap{
			{"GoToSocial → Mastodon, Misskey", "Deletions and edits of posts", "GoToSocial does not attach the author's signature, and these drop what is forwarded without one"},
			{"Posts without a linked data signature → Misskey", "Deletions, and changes of the author", "The same"},
			{"All → Misskey", "Edits of posts, except polls", "Misskey does not support them"},
			{"All → GoToSocial", "Deletions, and changes of the author", "It drops what is forwarded"},
			{"All → Akkoma", "Edits, deletions, and changes of the author", "It refuses originals that are forwarded"},
			{"Akkoma → all", "Edits, and changes of the author", "Akkoma does not send them to relays"},
			{"All → Mastodon", "Who boosted, and likes of posts of other servers", "Mastodon takes only the boosted post in, and records likes only of its own posts"},
			{"Mastodon in secure mode → a new installation of Akkoma 3.20", "All posts", "The actor with which Akkoma fetches has no inbox, so Mastodon refuses it and answers 401"},
			{"Mastodon 4.5 and later → Misskey", "Changes of the author", "Misskey's JSON-LD check refuses the WebFinger context of Mastodon's actors"},
			{"GoToSocial → all", "Edits by announcing a Create", "GoToSocial answers 404 for the URI of a Create"},
			{"Unlisted posts → my", "The posts", "my drops what comes from a relay and is not public"},
			{"All → all", "Pinned posts", "No software records a forwarded Add"},
			{"All → all", "Moves of accounts", "Mastodon does not sign them, and the others do not send them to relays; the servers of the followers get them directly"},
			{"All → my", "The undoing of a boost", "my asks the server it came from for it, and no software serves it"},
		},
	},
	"ja": {
		Title: "ActivityPub リレー",
		Lead:  "ActivityPub のリレーです。参加しているサーバーの公開の投稿を、互いに届けます。",
		Join:  "このリレーを登録する", JoinOpen: "どのサーバーも参加できます。リレーの応答がサーバーに届くと、配送が始まります。",
		JoinApproval: "参加には運営者の承認が要ります。リレーを登録したら、承認をお待ちください。",
		Software:     "ソフトウェア", Address: "登録する URL", ByInbox: "Mastodon、Misskey、my", ByActor: "Akkoma、GoToSocial",
		Admins: "参加サーバーの管理者は、受け取る投稿の条件を設定し、配送の状況を確かめられます。", AdminsLink: "サーバーの管理者としてログイン",
		Participants: "参加サーバー", NoParticipants: "まだありません。", Contact: "連絡先",
		Kept: "保存するもの", KeptLead: "投稿は配送のためだけに保存します。投稿を読んだり検索したりするページはありません。", What: "保存するもの", HowLong: "期間",
		Missing: "届かないもの", MissingLead: "送り手と受け手のソフトウェアの作りにより、リレーを通しても届かないものがあります。",
		Route: "送り手 → 受け手", Lost: "届かないもの", Why: "理由",
		AkkomaNote: "Akkoma の投稿の削除は、その投稿を署名付きで取得したサーバーに、Akkoma が直接送ります。",
		Operators:  "リレーの運営者の方へ",
		atMost:     "最長 ", untilChanged: "期限なし（なくなったアカウントからの削除を、この鍵で検証するため）", noEnd: "期限なし",
		whileParticipating: "期限なし（脱退したサーバーも、脱退したことを記録に残します）",
		day:                "日", hour: "時間",
		count: func(n int64, unit string) string { return strconv.FormatInt(n, 10) + " " + unit },
		Keeps: []keeps{
			{"受け取ったアクティビティ（投稿の本文を含む）。配送し終えるまで", logLong},
			{"アクティビティ・投稿・削除された作者のハッシュ値。二重に届けず、削除された投稿を復活させないため", seenLong},
			{"投稿の URL・ハッシュタグ・言語（本文は含まない）。条件で絞り込むため", tagsLong},
			{"アカウントとサーバーの公開鍵。署名を検証するため", keyLong},
			{"参加サーバーとその設定、配送の状況、失敗した配送への最近の応答", participantLong},
			{"ブロックしたドメインと、リレーの運営者・参加サーバーの管理者が行った操作の記録", recordLong},
		},
		Gaps: []gap{
			{"GoToSocial → Mastodon・Misskey", "投稿の削除、編集", "GoToSocial は作者の署名を付けず、相手は署名のない転送を捨てる"},
			{"LD 署名のない投稿 → Misskey", "削除、作者の更新", "同上"},
			{"すべて → Misskey", "投稿の編集（投票を除く）", "Misskey が対応していない"},
			{"すべて → GoToSocial", "削除、作者の更新", "転送されたものを捨てる"},
			{"すべて → Akkoma", "編集、削除、作者の更新", "転送された原本を拒む"},
			{"Akkoma → すべて", "編集、作者の更新", "Akkoma がリレーに送らない"},
			{"すべて → Mastodon", "ブーストの記録と、よそのサーバーの投稿へのいいね", "Mastodon は、ブーストの元の投稿だけを取り込み、いいねは自分のサーバーの投稿へのものだけを記録する"},
			{"secure mode の Mastodon → Akkoma 3.20 を新しく入れたもの", "すべての投稿", "Akkoma が取得に使う Actor に inbox がなく、Mastodon が受け付けずに 401 を返す"},
			{"Mastodon 4.5 以降 → Misskey", "作者の更新", "Misskey の JSON-LD の検証が、Mastodon の Actor の WebFinger の文脈を拒む"},
			{"GoToSocial → すべて", "Create の Announce による編集", "GoToSocial は Create の URI に 404 を返す"},
			{"未収載の投稿 → my", "投稿", "my は、リレーから届いた公開でない投稿を捨てる"},
			{"すべて → すべて", "ピン留め", "転送された Add を記録する実装がない"},
			{"すべて → すべて", "引っ越し", "Mastodon は署名を付けず、ほかの実装はリレーに送らない。フォロワーのいるサーバーには、元のサーバーが直接送る"},
			{"すべて → my", "ブーストの取り消し", "my は元のサーバーに取り消しを確かめに行くが、それを返す実装がない"},
		},
	},
}
