GO ?= go
STATICCHECK ?= $(GO) run honnef.co/go/tools/cmd/staticcheck@latest
GOVULNCHECK ?= $(GO) run golang.org/x/vuln/cmd/govulncheck@latest

# The nested modules, each with its own go.mod: workspacemd reads
# workspace.md and needs a YAML library, which the root may not import.
# They are released with the root at one version, from one commit, each
# requiring the root at exactly that version, with a replace => .. so the
# release commit can name a version the proxy does not serve yet.
SUBMODULES = workspacemd

.PHONY: build deps replaces test vet fmt tidy tidy-check lint vuln check extracted release release-commit clean

build:
	$(GO) build ./...
	@for m in $(SUBMODULES); do (cd $$m && $(GO) build ./...) || exit 1; done

# The module imports the standard library and the modules in ALLOWED
# alone. Extend ALLOWED here, and in boundary_test.go, together.
ALLOWED := github.com/ChristopherDavenport/agentecosystem github.com/ChristopherDavenport/agentworkspace

deps:
	@deps=$$($(GO) list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... \
	  | grep -v $(foreach m,$(ALLOWED),-e '^$(m)') || true); \
	  test -z "$$deps" || { echo "module depends on: $$deps"; exit 1; }

# Asserts every first-party require of a nested module has a replace.
replaces:
	@scripts/check-replaces.sh $(SUBMODULES)

test:
	$(GO) test -race ./...
	@for m in $(SUBMODULES); do (cd $$m && $(GO) test -race ./...) || exit 1; done

vet:
	$(GO) vet ./...
	@for m in $(SUBMODULES); do (cd $$m && $(GO) vet ./...) || exit 1; done

tidy:
	$(GO) mod tidy
	@for m in $(SUBMODULES); do (cd $$m && $(GO) mod tidy) || exit 1; done

# Fails when go mod tidy would change go.mod or go.sum, without writing,
# so a stray dependency shows up in make check and not only in CI's diff.
tidy-check:
	$(GO) mod tidy -diff
	@for m in $(SUBMODULES); do (cd $$m && $(GO) mod tidy -diff) || exit 1; done

fmt:
	gofmt -l . && test -z "$$(gofmt -l .)"

lint:
	$(STATICCHECK) ./...
	@for m in $(SUBMODULES); do (cd $$m && $(STATICCHECK) ./...) || exit 1; done

vuln:
	$(GOVULNCHECK) ./...
	@for m in $(SUBMODULES); do (cd $$m && $(GOVULNCHECK) ./...) || exit 1; done

# Everything CI runs, but extracted (it needs the network).
check: fmt tidy-check vet deps replaces lint vuln test

# Builds, vets and tests each nested module the way a consumer gets it:
# extracted, with the in-tree replace dropped. Skipped while the tree is
# ahead of the root release the module requires (scripts/check-extracted.sh).
extracted:
	@scripts/check-extracted.sh $(SUBMODULES)

# Cut a release:
#
#   make release VERSION=v0.1.0
#
# The root and every nested module are released at one version from one
# commit. The first thing release-commit does is point each nested module's
# root require at VERSION, a version that does not exist yet; the replace
# makes that resolve to the tree. Then the changelog's Unreleased section is
# dated, everything is checked, and one commit is made. The root is tagged
# VERSION and each nested module <module>/VERSION, all with the changelog
# section as the message. The branch and the root tag are pushed first and
# the nested tags after (a nested tag requires the root tag, which must be
# public before anyone resolves it); GitHub makes no events for a push of
# more than three tags, so the nested tags go together, at most three.
# TRAILER, when set, is appended to the commit message.
NESTED_TAGS = $(patsubst %,%/$(VERSION),$(SUBMODULES))

release: release-commit
	@awk -v v="$(VERSION)" '/^## /{p=($$2==v)} p' CHANGELOG.md | sed '1s/.*/$(VERSION)/' > .release-notes.tmp
	git tag -a $(VERSION) -F .release-notes.tmp
	@for m in $(SUBMODULES); do git tag -a $$m/$(VERSION) -F .release-notes.tmp || exit 1; done
	@rm -f .release-notes.tmp
	git push origin HEAD
	git push origin $(VERSION)
	git push origin --atomic $(NESTED_TAGS)

# The changelog is dated through a temp file rather than sed -i, which is
# a GNU-ism: BSD sed reads the argument after -i as a backup suffix, so
# the GNU spelling fails outright on macOS, where these releases are cut.
# The temp file is removed if sed dies, so a failed run leaves nothing
# untracked behind for the clean-tree gate to trip over next time.
# go mod tidy is free to move a requirement the bump just set, so what
# landed is read back and asserted before anything is committed.
release-commit:
	@test -n "$(VERSION)" || { echo "usage: make release VERSION=vX.Y.Z"; exit 1; }
	@test $(words $(NESTED_TAGS)) -le 3 || { echo "more than three nested tags would be pushed at once"; exit 1; }
	@test "$(origin SUBMODULES)" = file || { echo "do not override SUBMODULES here"; exit 1; }
	@grep -q '^## Unreleased$$' CHANGELOG.md || { echo "CHANGELOG.md has no Unreleased section"; exit 1; }
	@test -z "$$(git status --porcelain)" || { echo "working tree is not clean"; exit 1; }
	@scripts/versions.sh set $(VERSION) $(SUBMODULES)
	sed 's/^## Unreleased$$/## $(VERSION) - '"$$(date +%F)"'/' CHANGELOG.md > CHANGELOG.md.tmp \
	  && mv CHANGELOG.md.tmp CHANGELOG.md \
	  || { rm -f CHANGELOG.md.tmp; exit 1; }
	$(MAKE) tidy
	$(MAKE) check
	@scripts/versions.sh check $(VERSION) $(SUBMODULES)
	git add -A && git commit -q -m "Release $(VERSION)" $(if $(TRAILER),-m "$(TRAILER)")

clean:
	rm -rf .cache
