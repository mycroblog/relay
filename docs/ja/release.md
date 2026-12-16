# 版を公開する

`v1.2.3` のようなタグを push すると公開します。それまでは何も公開しません。`.github/workflows/release.yml` が、`task check` と短い障害試験を通してから、amd64 と arm64 のイメージを `ghcr.io/mycroblog/relay` に置き、バイナリと `SHA256SUMS` を付けて GitHub のリリースを作ります。`v1.2.3-rc.1` のようなタグは試験版になり、`latest` にはなりません。

タグを付ける前に、次を確かめます。

1. `main` で `task check` が通り、最後に定期実行した障害試験（ワークフロー `long`）も通っている。
2. `test/interop` に書いた版のサーバーで `task interop` が通る（[手順](../../test/interop/README.md)）。
3. 自分のアカウントに向けた `task cloud` が通る（[手順](../../test/cloud/README.md)）。CI ではできない確認です。通らなければ公開しません。
4. 配送かログを変えたなら、`task load` の結果が、リポジトリにある計測より遅くない（[手順](../../test/lab/README.md)）。
5. スキーマを変えたなら、前の版が新しいスキーマでも動く。`-allow-destructive` が要るなら、リリースの説明に書く。

その後で、

```sh
git tag -a v1.2.3 -m v1.2.3
git push origin v1.2.3
```

公開したら、コミットから作られたリリースの説明を読み、運営者がすることを書き足します。最初の 1 回は、組織の設定でパッケージ `relay` を公開にしてください。そうしないと、ほかの人は取得できません。
