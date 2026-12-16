# Publishing a version

Pushing a tag such as `v1.2.3` publishes; nothing is published before. `.github/workflows/release.yml` runs `task check` and a short failure test, puts the image for amd64 and arm64 at `ghcr.io/mycroblog/relay`, and makes a release on GitHub with the binaries and `SHA256SUMS`. A tag such as `v1.2.3-rc.1` makes a prerelease, which does not become `latest`.

Before the tag:

1. `task check` passes on `main`, and so do the last scheduled failure tests (the workflow `long`).
2. `task interop` passes with the versions of the servers in `test/interop` ([how](../../test/interop/README.md)).
3. `task cloud` passes against your own accounts ([how](../../test/cloud/README.md)). CI cannot do this. Publish nothing if it fails.
4. If the delivery or the log changed, `task load` is not slower than the measurements that the repository has ([how](../../test/lab/README.md)).
5. If the schema changed: the version before must go on working with the new schema. If `-allow-destructive` is needed, write so in the notes.

Then:

```sh
git tag -a v1.2.3 -m v1.2.3
git push origin v1.2.3
```

After it, read the notes that GitHub made from the commits, and add what operators have to do. The first time, make the package `relay` public in the settings of the organization, or nobody else can pull it.
