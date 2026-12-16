# 本物のクラウドでの確認

[ADR-0010 §3](../../project/adr/0010-verification.md) の「リリースの前に本物でも確かめる」ための手順。普段の契約テストは、Pub/Sub は公式のエミュレーター、AWS は moto に対して動く。ここでは、**同じ契約テスト**を、リリースする人のアカウントに向けて動かす。CI では動かさない。

試験は、名前が `t` と 26 文字の英数字で始まるトピック、サブスクリプション、キューを作り、終わると消す。途中で止めたときは残るので、最後の節のとおりに消す。費用は、どちらも無料枠か数円に収まる量である。

## Google Cloud

```sh
gcloud auth application-default login
export RELAY_CLOUD_PUBSUB_PROJECT=your-test-project
export RELAY_CLOUD_PUBSUB_REGION=asia-northeast1
# 次は、あれば確かめる。
export RELAY_CLOUD_PUBSUB_SERVICE_ACCOUNT=push@your-test-project.iam.gserviceaccount.com   # push の設定
export RELAY_CLOUD_GCP_SECRET=projects/P/secrets/S/versions/latest                         # PEM の秘密鍵を入れた secret
export RELAY_CLOUD_GCP_KMS_KEY=projects/P/locations/L/keyRings/R/cryptoKeys/K              # 対称の暗号鍵
task cloud
```

要る権限は、Pub/Sub 管理者（`roles/pubsub.admin`）と、確かめるものに応じて Secret Manager のシークレット アクセサー、Cloud KMS の暗号化と復号、サービスアカウント ユーザー。

## AWS

```sh
export AWS_PROFILE=your-test-profile AWS_REGION=ap-northeast-1
export RELAY_CLOUD_AWS=1
# 次は、あれば確かめる。
export RELAY_CLOUD_AWS_SECRET=relay-test-key      # PEM の秘密鍵を入れた Secrets Manager の secret
export RELAY_CLOUD_AWS_KMS_KEY=alias/relay-test   # 対称の暗号鍵
task cloud
```

要る権限は、`t*` という名前の SQS のキューと SNS のトピックの作成・設定・送受信・削除・一覧と、確かめるものに応じて `secretsmanager:GetSecretValue`、`kms:Encrypt`、`kms:Decrypt`。

両方の変数を設定すれば、1 度に両方を確かめる。片方だけなら、もう片方の試験は飛ばす。

## 途中で止めたとき

残ったものは、名前が `t` と 26 文字の英数字で始まる。専用のプロジェクトかアカウントで動かしていれば、見分けに迷わない。

```sh
gcloud pubsub subscriptions list --format='value(name)' --filter='name ~ /t[a-z0-9]{26}-'
gcloud pubsub topics list --format='value(name)' --filter='name ~ /t[a-z0-9]{26}-'
aws sqs list-queues --queue-name-prefix t
aws sns list-topics
```

一覧を見て確かめてから、1 つずつ消す。

## 記録

リリースの記録に、日付、版、飛ばした試験を書く。通らなければ公開しない。
