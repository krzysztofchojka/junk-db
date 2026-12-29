# Świadek junk-db w kontenerze. Buduj z katalogu głównego repozytorium.
FROM alpine:3.22 AS kontener
RUN apk add --no-cache su-exec ca-certificates && adduser -S -D -H -h /var/lib/junk-db junkdb \
 && mkdir -p /data /etc/systemd/system && ln -s /data/db /var/lib/junk-db
COPY deploy/junk-db.service deploy/junk-db-update.service deploy/junk-db-update.path /etc/systemd/system/
COPY --chmod=755 deploy/fly/start.sh /start.sh
COPY --chmod=755 deploy/fly/systemctl.sh /usr/local/bin/systemctl
CMD ["/start.sh"]

FROM alpine:3.22 AS pobierz
RUN apk add --no-cache curl openssl
COPY internal/update/release.pub /pub
ARG TARGETARCH=amd64 VERSION
RUN set -eu; cd /tmp; u=https://github.com/krzysztofchojka/junk-db/releases/download/v$VERSION; f=junk-db-linux-$TARGETARCH; \
 for x in SHA256SUMS SHA256SUMS.sig $f.tar.gz; do curl -fsSLO $u/$x; done; \
 openssl pkeyutl -verify -pubin -inkey /pub -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig; \
 grep " $f.tar.gz\$" SHA256SUMS | sha256sum -c -; \
 tar -xzf $f.tar.gz $f; install -m 755 $f /junk-db

FROM kontener
COPY --from=pobierz /junk-db /usr/local/bin/junk-db
