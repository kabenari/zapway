# configs

Shipped, read-only configuration data, embedded in the gateway binary by
`embed.go`. Today that is the model catalogue, `pricing.yaml`.

## Pricing

Prices are **USD per 1,000,000 tokens**. The gateway converts them once at load
to integer nano-USD, so cost arithmetic is exact. A request's cost is
`uncached prompt tokens x input + cached prompt tokens x cached input + completion tokens x output`,
rounded once to whole nano-USD.

### Schema

```yaml
version: 1               # schema version; this binary understands 1
currency: USD            # only USD
updated: 2026-12-01      # date the prices were last checked
models:
  - provider: openai                 # provider TYPE (manifest id), never an org-chosen slug
    id: gpt-4o                       # upstream model id, as in models.upstream_id
    aliases: [gpt-4o-2024-08-06]     # optional extra ids that price the same
    input_per_mtok: 2.50
    output_per_mtok: 10.00
    cached_input_per_mtok: 1.25      # optional; defaults to input
    context_window: 128000           # optional, informational
    max_output_tokens: 16384         # optional, informational
    modalities: [text, image]        # optional, informational
```

The file is parsed strictly: unknown fields, a second YAML document, a wrong
`version` or `currency`, a missing input or output price, a negative or
non-finite price, a cached price above the input price, and duplicate ids or
aliases are all errors. Matching is exact and case-sensitive; there is no
globbing. A model that goes by several ids lists them under `aliases`.

### Three layers, merged per field

Lowest to highest:

1. **The embedded catalogue** (`pricing.yaml`), replaced by every release.
2. **The operator override file**, outside the binary.
3. **The model's `pricing_override`** in the config store (admin API / UI),
   live without a restart.

Each price field (`input_per_mtok`, `output_per_mtok`, `cached_input_per_mtok`)
is resolved on its own: the highest layer that sets it wins. An override that
sets only `output_per_mtok` keeps the catalogue's input price. An override for a
model the catalogue does not list defines it, and needs both input and output
to be priced.

### The override file

Same schema as the catalogue, except an entry may set any subset of the prices
and `updated` is optional.

- Default location: `pricing.override.yaml` in the directory of `-db-path`. In the
  compose stack that is `/data/pricing.override.yaml` on the `gateway-data` volume.
- Change it with `-pricing-override` or `GW_PRICING_OVERRIDE`.
- An explicit path that does not exist is a startup error. A missing default file
  is fine.
- A malformed file, or one over 1 MiB, stops the gateway: silently ignoring an
  override would silently mis-bill.
- It is read once at startup. Restart to apply a change. (`pricing_override` on
  a model is live.)
- A partial entry for a model that a release dropped from the catalogue logs a
  warning and leaves that model unpriced. It never stops the gateway, so an
  upgrade cannot brick a deployment.

### Why upgrades keep your prices

A release replaces only the embedded catalogue. The override file lives on the
data volume and the per-model override lives in the database, so neither is
touched. Because merging is per field, fields you did not override follow the
new catalogue.

### Unpriced models

A model is **priced** only when both input and output prices are set (an explicit
`0` is a price: a free model). For an unpriced model the gateway:

- records cost `0` in rollups and marks the usage event unpriced;
- omits the `x-gw-cost` header (unknown is not `$0`);
- logs one warning per provider type and model.

To mark a local model free and silence the warning, set
`{"input_per_mtok": 0, "output_per_mtok": 0}` as its `pricing_override`.

Embedding models produce no output tokens, so price them with
`"output_per_mtok": 0` (for example `{"input_per_mtok": 0.1, "output_per_mtok": 0}`
as the `pricing_override`). An input-only price leaves the model unpriced: cost
is recorded as `0` and the gateway warns once.

`x-gw-cost` is sent on non-stream responses only. Headers precede the first byte
of a stream, so streamed cost is visible in rollups instead.

### Updating a price (contributors)

1. Copy the price from the vendor's published price page. Never write one from
   memory, and put the page URL in a comment above the rows.
2. Set `updated` to the day you checked.
3. Run `make test`. `TestShippedCatalogueIsValid` checks the structure.
