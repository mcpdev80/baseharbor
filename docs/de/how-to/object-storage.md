# Uploads mit S3 speichern

Applications konsumieren S3-kompatible Bindungen, ohne das Storage-Produkt im portablen Intent festzuschreiben.

Mit `baha` und konfiguriertem Runtime-Target:

```bash
baha app new media-api --stack go --http --s3
cd media-api
baha plan
baha up -e dev
baha app env --format json
```

Das Go-Scaffold bereitet AWS SDK und `HeadBucket`-Verifikation vor; es erzeugt keinen Upload-Endpunkt.

| Bindung | Zweck |
| --- | --- |
| `S3_ENDPOINT`, `S3_BUCKET` | Endpunkt und Application-Bucket |
| `AWS_REGION` | SDK-Region |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | Geschützte Application-Zugangsdaten |
| `AWS_CA_BUNDLE` | TLS-Vertrauen |

Im eigenen Handler mit `s3Client`, `bucket`, Request-Kontext `ctx` und `io.Reader` namens `photo`:

```go
key := "products/mug-42/photo.jpg"
_, err := s3Client.PutObject(ctx, &s3.PutObjectInput{
    Bucket: &bucket,
    Key: &key,
    Body: photo,
})
```

SDK-Fehler behandeln, bevor der Objektschlüssel in Geschäftsdaten landet. Zugangsdaten bleiben in Bindungen; speichere Objektschlüssel statt credential-haltiger URLs. `baha doctor` prüft Storage, Uploads gehören in [Backup/Restore](backup-restore.md).

## Laufzeit- und Host-Voraussetzungen

Object Storage nutzt den gemanagten SeaweedFS-Provider (S3-kompatible Storage). Es gelten diese
Laufzeit- und Host-Voraussetzungen:

- **Provider-Image.** Das SeaweedFS-Provider-Image ist `docker.io/chrislusf/seaweedfs:4.47`
  (im Go-Source festgelegt als `ProviderImage` in `internal/objectstorage/seaweedfs.go`). Das
  Container-Entry-Point stellt das `weed`-Binary bereit, das der Provider für Verwaltung und
  Verifikation verwendet.
- **Lokale Laufzeit.** Zur Bereitstellung der gemanagten Compose-Dienste ist ein laufendes
  Docker- oder Podman-Laufzeitsystem erforderlich (zur rootless Einrichtung
  [Losgeht's](../tutorials/getting-started.md), EN `[getting started](getting-started.md)`).

Wenn BaseHarbor die CI-Qualifizierung für diesen Provider ausführt, wählt der Lauf exakt eine
Container-Runtime. Bei `BASEHARBOR_TEST_RUNTIME=docker` (Runtime dieser Akzeptanzsuite) muss das
Hostsystem eine rootless Docker-Engine bereitstellen; der Lauf bereitet sie über
`scripts/ci-core-rootless-runtime.sh` vor (Installation von `docker-ce-rootless-extras` für
`dockerd-rootless-setuptool.sh` und Einrichtung des rootless Daemons). Die Akzeptanzprüfung
verifiziert danach einen echten S3-Schreib/Lese/Lösch-Vorgang über die Laufzeit und listet den
Bucket mit dem SeaweedFS-`weed shell`-Befehl in seinem Container. Dieses Dokument ändert keine
Produkt- oder CI-Dateien; es trägt nur die dokumentierten Voraussetzungen nach.

[Kanonische Anleitung (EN)](https://mcpdev80.github.io/baseharbor/how-to/object-storage/).
