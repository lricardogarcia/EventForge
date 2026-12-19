# Each target runs scripts/dev.mjs, which also works without make:
#   node scripts/dev.mjs <task>
TASKS := setup up observe down logs lint test test-integration test-e2e test-observability chaos secrets security verify demo bench
.PHONY: help $(TASKS)

help:
	@node scripts/dev.mjs

$(TASKS):
	@node scripts/dev.mjs $@ $(ARGS)
