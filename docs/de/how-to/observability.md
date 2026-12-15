# Requests beobachten

Verwende OpenTelemetry für Traces, normale Application-Logs für Logging und OpenMetrics für Metriken. Provider-Placement bleibt Deployment-Konfiguration.

Mit `baha` und konfiguriertem Runtime-Target:

```bash
baha app setup new observed-api --stack go --http --telemetry
cd observed-api
baha app plan
baha app up -e dev
baha app doctor
```

Das Scaffold ergänzt OpenTelemetry SDK und OTLP-HTTP-Exporter. `.env.example` benennt Endpunkt, Service-Namen, Protokoll, Resource Attributes und Zertifikatsbindungen; geschützte Werte werden zur Laufzeit geliefert.

Nach Telemetrie-Initialisierung im eigenen HTTP-Handler:

```go
tracer := otel.Tracer("orders")
ctx, span := tracer.Start(request.Context(), "calculate-order-total")
defer span.End()
// Pass ctx to database and outbound HTTP operations.
```

`ctx` an Datenbank-/HTTP-Aufrufe weitergeben. Ein Exporter instrumentiert nicht automatisch jede Operation; ergänze Spans oder Instrumentierungsbibliotheken.

`baha app data env --format json` zeigt maskierte Bindungen; `baha app logs app` liest Workload-Logs. Doctor verifiziert Capabilities, einen Fach-Span beweist erst ein tatsächlicher Request durch instrumentierten Code. Grafana oder andere Visualisierung ist optionales Ecosystem-Tooling. Für die Version v0.4.28 ist Perses die optionale, provider-basierte Visualisierungsoberfläche: sie wird bei v0.55.1 fixiert, ist keine Anwendungsfähigkeit und kein Teil des Pflicht-Core-Bundles. `baha app perses status` meldet `not_configured`, wenn die Oberfläche nicht ausgewählt ist oder ihr Pin ungültig oder nicht verfügbar ist, und `configured_unverified`, wenn sie mit gültigem Pin ausgewählt ist. Dieser Core enthält keine Perses-Gesundheitsprüfung; `verified` ist daher derzeit nicht erreichbar. Die normative Zustandsdefinition steht in [Management surface access v1](../spec/management-access-v1.md).

[Kanonische Anleitung (EN)](https://mcpdev80.github.io/baseharbor/how-to/observability/).


Technische Bezeichner: `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`.
