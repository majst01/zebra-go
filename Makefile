# zebra-rs checkout and binary the schema is taken from.
ZEBRA_RS_DIR ?= ../zebra-rs
ZEBRA_RS     ?= $(ZEBRA_RS_DIR)/target/release/zebra-rs
ZEBRA_YANG   ?= $(ZEBRA_RS_DIR)/zebra-rs/yang
# --feature flags the schema is dumped with, e.g. FEATURES="insomnia".
FEATURES     ?=

.PHONY: all generate update-schema test test-zebra check-generated

all: generate test

## Regenerate zebraconfig/zz_generated.go from schema/zebra-rs-schema.json.
generate:
	go generate ./...

## Dump the schema from a zebra-rs binary, then regenerate.
update-schema:
	$(ZEBRA_RS) --yang-path $(ZEBRA_YANG) $(foreach f,$(FEATURES),--feature $(f)) --dump-schema > schema/zebra-rs-schema.json
	$(MAKE) generate

## Unit tests; the zebra-rs checks are skipped without a binary.
test:
	go vet ./...
	go test -short ./...

## Every test, checking with zebra-rs (--check-config).
test-zebra:
	ZEBRA_RS_BIN=$(abspath $(ZEBRA_RS)) ZEBRA_RS_YANG=$(abspath $(ZEBRA_YANG)) go test ./...

## Fail when the generated code is not what the vendored schema gives.
check-generated: generate
	git diff --exit-code -- zebraconfig/zz_generated.go
