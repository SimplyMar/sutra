# When to use Sutra

Sutra is one of several ways to run work that must survive a crash. This page helps you pick one. Facts about other projects come from their own documentation, checked on 28 December 2026. Follow the links for their current state.

## Choose Sutra when

- Your services are written in Go.
- A process has several steps and may wait for minutes, days or an approval. Examples are order fulfillment, payments with refunds, customer onboarding and document processing.
- You want a separate workflow server with a web console, and PostgreSQL as its only required dependency.
- You can run a beta, and you will test recovery and capacity with your own workload.

## Choose something else when

- You need SDKs for several languages, a managed cloud service or a long production record.
- You need replication across regions. Sutra runs in a single cluster.
- You only need background jobs with retries. A job queue is simpler.
- You need more throughput than one PostgreSQL database can give you. See the [benchmark report](../../benchmarks/results/2026-12-14-15/report.md) for measured results and missed targets.

## Compare the options

| Project | How it runs | Languages | Consider it when |
| --- | --- | --- | --- |
| **Sutra** | One server binary and PostgreSQL. Your workers connect over HTTP. | Go SDK and an HTTP API | You want workflows and a console for Go services, with few parts to operate. |
| [Temporal](https://github.com/temporalio/temporal) | A workflow service with [PostgreSQL, MySQL or Cassandra](https://docs.temporal.io/temporal-service/persistence), or [managed cloud](https://docs.temporal.io/evaluate/understanding-temporal). [SQLite is for development and testing](https://docs.temporal.io/self-hosted-guide/embedded-server). | [Go, Java, Python, TypeScript, .NET and more](https://docs.temporal.io/encyclopedia/architecture/temporal-sdks) | You need workflows across services written in several languages. |
| [DBOS Transact](https://github.com/dbos-inc/dbos-transact-golang) | A [library in your Go application with state in PostgreSQL](https://docs.dbos.dev/golang/integrating-dbos). | [Go, Python, TypeScript, Java and Rust](https://docs.dbos.dev/) | You want durable steps without operating a separate workflow server. |
| [Hatchet](https://github.com/hatchet-dev/hatchet) | A [self-hosted control plane with PostgreSQL](https://docs.hatchet.run/self-hosting), or managed cloud. | [Python, TypeScript, Go and Ruby](https://docs.hatchet.run/v1) | You want [task queues, DAGs and durable tasks](https://docs.hatchet.run/v1) in one platform. |
| [River](https://github.com/riverqueue/river) | A job queue library for PostgreSQL, with [experimental SQLite support](https://riverqueue.com/docs/sqlite). | [Go, Java, Ruby, Rust and TypeScript](https://riverqueue.com/docs) | You need background jobs with [transactional enqueueing](https://riverqueue.com/docs/transactional-enqueueing). |
| [Restate](https://docs.restate.dev/) | [One server binary; single nodes need a persistent volume, and clusters need object storage for snapshots](https://docs.restate.dev/server/overview). Your [application services run separately](https://docs.restate.dev/hosting/overview). Server: [BSL 1.1 (v1.8.2)](https://github.com/restatedev/restate/blob/v1.8.2/LICENSE). | [Go SDK](https://github.com/restatedev/sdk-go) plus [TypeScript, Java, Kotlin, Python, Rust and Ruby](https://docs.restate.dev/foundations/key-concepts) | You want durable service handlers or [stateful entities with one writer per key](https://docs.restate.dev/foundations/services). |
| [Inngest](https://www.inngest.com/docs/self-hosting) | [A self-hosted single node uses SQLite and in-process Redis by default; external PostgreSQL and Redis are optional](https://www.inngest.com/docs/self-hosting#using-external-services). Server: [SSPL 1.0, with a future Apache 2.0 license provision](https://github.com/inngest/inngest/blob/367eacf063c31c987b9c8b61e1230a45a14bc53c/LICENSE.md). | [TypeScript, Python and Go SDKs](https://www.inngest.com/docs/sdks) | You want [event-driven durable functions](https://www.inngest.com/docs/durable-execution/durable-workflows) on your own compute with [batching and throttling](https://www.inngest.com/docs/durable-execution/flow-control). |
| [Trigger.dev](https://trigger.dev/docs/introduction) | [Self-hosted webapp and workers](https://trigger.dev/docs/self-hosting/overview); [Docker Compose](https://github.com/triggerdotdev/trigger.dev/blob/v4.9.10/hosting/docker/webapp/docker-compose.yml) bundles PostgreSQL, Redis, ClickHouse, S2 Lite, a registry and object storage. Core server: [Apache 2.0 (v4.9.10)](https://github.com/triggerdotdev/trigger.dev/blob/4481d90bb57b8dbd93429e2a39f606152e79cdb4/LICENSE). | [TypeScript/JavaScript SDK](https://github.com/triggerdotdev/trigger.dev#key-features); Go services can trigger tasks via the [HTTP API](https://trigger.dev/docs/management/tasks/trigger). | You want [TypeScript background tasks](https://trigger.dev/docs/how-it-works) with queues, retries, waits and tracing. |

## Sutra and Temporal

Sutra borrows Temporal's model: deterministic workflows, activities, signals, timers and replay. The main differences are:

- Sutra has one server binary and stores state only in PostgreSQL. Search uses the same database.
- Sutra has no query or update calls. A workflow publishes its state with `SetState`, and your API reads it.
- Sutra has one SDK, for Go. Temporal has a larger feature set, community and production record.
- Temporal histories cannot be imported. Plan to finish old runs on Temporal and start new runs on Sutra.

See [Moving from Temporal](moving-from-temporal.md) for a call-by-call mapping.

## Know the limits first

- Activities can run more than once after a crash. Use [idempotency keys](../concepts/activities.md) for payments, emails and other external effects. This applies to every engine that retries external work.
- Without a Cloud Storage bucket, closed runs stay in PostgreSQL and the database keeps growing. Plan disk space for this.
- Production needs a [highly available PostgreSQL](self-hosting.md#production-database), because workflows stop while the database is down.

## Try it

[Run an order workflow with Docker](getting-started.md), then [stop the worker and watch it recover](service-integration.md).
