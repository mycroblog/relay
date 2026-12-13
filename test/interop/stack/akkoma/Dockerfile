# Akkoma publishes a release zip and no image. The zip is pinned by its SHA-256.
FROM debian:bookworm-20261020-slim@sha256:7ff6ba31527b9e336162fa061746c366c4b2032f4d2cff2078bea43f78efe3f8
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates curl unzip libncurses5 libmagic1 \
	&& rm -rf /var/lib/apt/lists/*
RUN curl -fsSL -o /tmp/a.zip https://akkoma-updates.s3-website.fr-par.scw.cloud/v3.20.0/akkoma-amd64.zip \
	&& echo "7f8f3bcdfa823f33d3ae90ce7b5af3e55f3472fc2e614c4d28f6d3c332464152  /tmp/a.zip" | sha256sum -c - \
	&& unzip -q /tmp/a.zip -d /tmp/a && mv /tmp/a/release /opt/akkoma && rm -rf /tmp/a /tmp/a.zip \
	&& mkdir -p /var/lib/akkoma/uploads /var/lib/akkoma/static
COPY entrypoint.sh /entrypoint.sh
ENV AKKOMA_CONFIG_PATH=/etc/akkoma/config.exs LANG=C.UTF-8 ELIXIR_ERL_OPTIONS=+fnu
ENTRYPOINT ["/entrypoint.sh"]
