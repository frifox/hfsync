# make                    the same as: make app sign install
# make app                builds dist/HFSync.app, signed for use on this Mac
# make install            builds it, then moves it to /Applications
# make app sign           builds it signed with your Developer ID
# make app sign install   the same, then installs it
#
# DEST=<folder> installs somewhere else: make install DEST=/Volumes/Disk/apps
# IDENTITY=<name> signs with another certificate.

NAME      = HFSync.app
BUNDLE_ID = com.denis.hfsync
DEST     ?= /Applications
TARGET    = $(DEST)/$(NAME)

# "sign" is a word added to the goal, not a step of its own. Without it, the app
# gets an Apple Development signature, so that macOS sees each build as the same
# app and doesn't ask for permissions again; or an ad-hoc one if there is none.
ifneq ($(filter sign,$(MAKECMDGOALS)),)
IDENTITY ?= Developer ID Application
else
DEV_ID   := $(shell security find-identity -v -p codesigning | awk '/"Apple Development: / {print $$2; exit}')
IDENTITY ?= $(or $(DEV_ID),-)
endif

.DEFAULT_GOAL := all
.PHONY: all app sign install can-install

all:
	@$(MAKE) app sign install

# can-install goes first, so that a refusal doesn't wait for the build.
app: $(if $(filter install,$(MAKECMDGOALS)),can-install)
	IDENTITY="$(IDENTITY)" ./build.sh

install: app
	@if [ -e "$(DEST)/$(NAME)" ]; then rm -rf "$(DEST)/$(NAME)"; fi
	@ditto --norsrc --noextattr --noacl "dist/$(NAME)" "$(TARGET)"
	@codesign --verify --strict "$(TARGET)"
	@rm -rf "dist/$(NAME)"
	@echo "Installed $(TARGET)"

# Only replaces HFSync itself, and not while it runs: it may be copying models.
can-install:
	@if [ ! -d "$(DEST)" ]; then echo "The folder '$(DEST)' doesn't exist." >&2; exit 1; fi
	@if [ -e "$(TARGET)" ]; then \
		id=$$(plutil -extract CFBundleIdentifier raw "$(TARGET)/Contents/Info.plist" 2>/dev/null); \
		if [ "$$id" != "$(BUNDLE_ID)" ]; then \
			echo "$(TARGET) is another app ($$id): not replaced." >&2; exit 1; \
		fi; \
		if pgrep -qf "$(TARGET)/Contents/MacOS/"; then \
			echo "HFSync is running from $(DEST): quit it first." >&2; exit 1; \
		fi; \
	fi

sign:
	@$(if $(filter app install,$(MAKECMDGOALS)),:,echo "usage: make app sign, or make app sign install" >&2; exit 2)
