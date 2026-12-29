-include .config

#
# Environment
#

# Package info

PKG_NAME := magitrickle
PKG_DESCRIPTION := DNS-based routing application
PKG_LICENSE := GPL-3.0-or-later
PKG_URL := https://magitrickle.dev
PKG_MAINTAINER := Vladimir Avtsenov <vladimir.lsk.cool@gmail.com>

ifeq ($(strip $(PKG_VERSION)),)
	TAG := $(shell git describe --tags --abbrev=0 --match '[0-9]*.[0-9]*' 2> /dev/null)
	COMMITS_SINCE_TAG := $(shell [ -n "$(TAG)" ] && git rev-list $(TAG)..HEAD --count 2>/dev/null || echo 0)

	ifneq ($(strip $(TAG)),)
		ifeq ($(strip $(COMMITS_SINCE_TAG)),0)
			PKG_VERSION := $(shell echo "$(TAG)" | sed 's/-rev[0-9]*$$//')
			TAG_REVISION := $(shell echo "$(TAG)" | grep -oE 'rev[0-9]+$$' | sed 's/rev//')
			ifneq ($(strip $(TAG_REVISION)),)
				PKG_REVISION ?= $(TAG_REVISION)
			endif
		endif
	endif

	ifeq ($(strip $(PKG_VERSION)),)
		PKG_VERSION_PRERELEASE := $(if $(TAG),$(shell echo "$(TAG)" | sed 's/-rev[0-9]*$$//' | awk -F. 'BEGIN{OFS="."} {$$NF=$$NF+1; print}'),0.0.0)
		PRERELEASE_DATE := $(shell date -u +%Y%m%d%H%M%S)
		COMMIT := $(shell git rev-parse --short HEAD)
		PKG_VERSION := $(PKG_VERSION_PRERELEASE)~git$(PRERELEASE_DATE).$(COMMIT)
	endif
endif
ifeq ($(strip $(PKG_VERSION_DISPLAY)),)
	ifeq ($(strip $(PKG_VERSION_PRERELEASE)),)
		PKG_VERSION_DISPLAY := $(PKG_VERSION)
	else
		PKG_VERSION_DISPLAY := $(PKG_VERSION_PRERELEASE) ($(COMMIT))
	endif
endif
PKG_VERSION_APK := $(shell echo "$(PKG_VERSION)" | sed -E 's/~git([0-9]+)\.[^.]+$$/_pre\1/')
PKG_REVISION ?= 1

# Export variables for recursive make executions

export PKG_VERSION
export PKG_REVISION
export PKG_VERSION_DISPLAY
export PKG_VERSION_PRERELEASE

# Directories

BUILDS_DIR := ./.build
STAMPS_DIR := $(BUILDS_DIR)/.stamps

UNIQUE_NAME := $(PLATFORM)_$(TARGET)
BUILD_DIR := $(BUILDS_DIR)/$(UNIQUE_NAME)
COMPILE_DIR := $(BUILD_DIR)/compile

ROOT_DIR := $(BUILD_DIR)/root
ROOT_APK_DIR := $(BUILD_DIR)/root_apk
BIN_DIR := $(ROOT_DIR)/bin
ETC_DIR := $(ROOT_DIR)/etc
LIB_DIR := $(ROOT_DIR)/lib
USRSHARE_DIR := $(ROOT_DIR)/usr/share
STATE_DIR := $(ROOT_DIR)/var/lib/magitrickle

WEBUI_TARGET := magitrickle

ifeq ($(PLATFORM),entware)
	BIN_DIR := $(ROOT_DIR)/opt/bin
	ETC_DIR := $(ROOT_DIR)/opt/etc
	LIB_DIR := $(ROOT_DIR)/opt/lib
	USRSHARE_DIR := $(ROOT_DIR)/opt/usr/share
	STATE_DIR := $(ROOT_DIR)/opt/var/lib/magitrickle

	GO_TAGS += entware
	ifeq ($(filter %_kn,$(TARGET)),$(TARGET))
		GO_TAGS += entware_kn
		WEBUI_TARGET := magitrickle-keenetic
	endif
endif

ifeq ($(PLATFORM),openwrt)
	BIN_DIR := $(ROOT_DIR)/usr/bin
	ETC_DIR := $(ROOT_DIR)/etc
	LIB_DIR := $(ROOT_DIR)/lib
	USRSHARE_DIR := $(ROOT_DIR)/usr/share
	STATE_DIR := $(ROOT_DIR)/etc/magitrickle/state

	GO_TAGS += openwrt
endif

IPK_DIR := $(BUILD_DIR)/ipk
IPK_CONTROL_DIR := $(IPK_DIR)/control

APK_DIR := $(BUILD_DIR)/apk

# Build properties

# With cgo (on by default when the target matches the build machine) the binary needs glibc, which OpenWrt does not have.
GO_FLAGS := \
	CGO_ENABLED=0 \
	$(if $(GOOS),GOOS="$(GOOS)") \
	$(if $(GOARCH),GOARCH="$(GOARCH)") \
	$(if $(GOMIPS),GOMIPS="$(GOMIPS)") \
	$(if $(GOARM),GOARM="$(GOARM)") \
	$(if $(GO386),GO386="$(GO386)") \

GO_PARAMS = -v -trimpath -ldflags="-X 'magitrickle/constant.Version=$(PKG_VERSION)' -X 'magitrickle/constant.BuildTarget=$(TARGET)' -X 'magitrickle/constant.PackageRevision=$(PKG_REVISION)' -w -s" $(if $(GO_TAGS),-tags "$(GO_TAGS)")

ifeq ($(shell id -u),0)
	ROOT_WRAP :=
else
	ROOT_WRAP := fakeroot --
endif

# Incremental data

BACKEND_DEPENDENCIES := ./src/backend/go.mod ./src/backend/go.sum
BACKEND_SOURCES := $(shell find ./src/backend -type f -name '*.go' 2>/dev/null)
BACKEND_SOURCES += $(BACKEND_DEPENDENCIES)
BACKEND_BUILD_PROPERTIES := CGO_ENABLED=0 PLATFORM=\"$(PLATFORM)\" TARGET=\"$(TARGET)\" GOOS=\"$(GOOS)\" GOARCH=\"$(GOARCH)\" GOMIPS=\"$(GOMIPS)\" GOARM=\"$(GOARM)\" GO386=\"$(GO386)\" GO_TAGS=\"$(GO_TAGS)\" PKG_VERSION=\"$(PKG_VERSION)\" PKG_REVISION=\"$(PKG_REVISION)\" NO_UPX=\"$(NO_UPX)\"

FRONTEND_DIR := $(or $(PREBUILT_WEBUI),$(BUILDS_DIR)/frontend-$(WEBUI_TARGET))

# Packaging data

BUILD_KEY_APK_SEC ?= private-key.pem
BUILD_KEY_APK_PUB ?= public-key.pem

#
# Targets
#

.PHONY: _return_export_dynamic_env all clear clean download download_backend download_frontend redownload redownload_backend redownload_frontend build build_backend build_frontend rebuild rebuild_backend rebuild_frontend prepare_files package package_ipk FORCE

all: download build package

_return_export_dynamic_env:
	@bash -c 'printf "COMMIT=%q\n" "$(COMMIT)"'
	@bash -c 'printf "COMMITS_SINCE_TAG=%q\n" "$(COMMITS_SINCE_TAG)"'
	@bash -c 'printf "PKG_REVISION=%q\n" "$(PKG_REVISION)"'
	@bash -c 'printf "PKG_VERSION=%q\n" "$(PKG_VERSION)"'
	@bash -c 'printf "PKG_VERSION_DISPLAY=%q\n" "$(PKG_VERSION_DISPLAY)"'
	@bash -c 'printf "PKG_VERSION_PRERELEASE=%q\n" "$(PKG_VERSION_PRERELEASE)"'
	@bash -c 'printf "PRERELEASE_DATE=%q\n" "$(PRERELEASE_DATE)"'
	@bash -c 'printf "TAG=%q\n" "$(TAG)"'

clear:
	rm -rf "$(BUILDS_DIR)/frontend" "$(BUILDS_DIR)/frontend-$(WEBUI_TARGET)"
	rm -rf "$(BUILD_DIR)"

clean:
	rm -rf "$(BUILDS_DIR)"

redownload: redownload_backend redownload_frontend

download: download_backend download_frontend

rebuild: rebuild_backend rebuild_frontend

build: build_backend build_frontend

# Backend

$(STAMPS_DIR)/download-backend: $(BACKEND_DEPENDENCIES)
	cd ./src/backend && go mod tidy

	@mkdir -p $(STAMPS_DIR)
	@touch "$(STAMPS_DIR)/download-backend"

download_backend: $(STAMPS_DIR)/download-backend

redownload_backend:
	@rm -f "$(STAMPS_DIR)/download-backend"
	$(MAKE) download_backend

$(STAMPS_DIR)/build-properties-backend-$(UNIQUE_NAME): FORCE
	@mkdir -p $(STAMPS_DIR)
	@echo "$(BACKEND_BUILD_PROPERTIES)" | cmp -s - $@ || echo "$(BACKEND_BUILD_PROPERTIES)" > $@

$(STAMPS_DIR)/build-backend-$(UNIQUE_NAME): $(STAMPS_DIR)/download-backend $(BACKEND_SOURCES) $(STAMPS_DIR)/build-properties-backend-$(UNIQUE_NAME)
	mkdir -p "$(COMPILE_DIR)"
	cd ./src/backend && $(GO_FLAGS) go build $(GO_PARAMS) -o "../../$(COMPILE_DIR)/magitrickled" ./cmd/magitrickled
ifeq ($(NO_UPX),)
ifneq ($(filter $(GOARCH),riscv64 mips64 mips64le loong64),$(GOARCH))
	upx -9 --lzma "$(COMPILE_DIR)/magitrickled"
endif
endif

	@mkdir -p $(STAMPS_DIR)
	@touch "$(STAMPS_DIR)/build-backend-$(UNIQUE_NAME)"

build_backend: $(STAMPS_DIR)/build-backend-$(UNIQUE_NAME)

rebuild_backend:
	@rm -f "$(STAMPS_DIR)/build-backend"
	$(MAKE) build_backend

# Frontend

build_frontend: $(FRONTEND_DIR)/index.html

ifndef PREBUILT_WEBUI
FRONTEND_DEPENDENCIES := src/frontend/package.json $(wildcard src/frontend/bun.lock src/frontend/bunfig.toml)
FRONTEND_SOURCES := $(shell find src/frontend/src src/frontend/static/magitrickle -type f 2>/dev/null)
FRONTEND_SOURCES += $(wildcard src/frontend/Makefile src/frontend/index.html src/frontend/vite.config.ts \
	src/frontend/webui.config.ts src/frontend/svelte.config.js src/frontend/tsconfig.json)
FRONTEND_BUILD_PROPERTIES = $(shell git -C src/frontend rev-parse HEAD) $(WEBUI_TARGET) $(PKG_VERSION_DISPLAY) $(PKG_VERSION_PRERELEASE)

src/frontend/package.json:
	git submodule update --init -- src/frontend

$(STAMPS_DIR)/download-frontend: $(FRONTEND_DEPENDENCIES)
	cd src/frontend && bun install --frozen-lockfile

	@mkdir -p $(STAMPS_DIR)
	@touch "$(STAMPS_DIR)/download-frontend"

download_frontend: $(STAMPS_DIR)/download-frontend

redownload_frontend:
	@rm -f "$(STAMPS_DIR)/download-frontend"
	$(MAKE) download_frontend

$(STAMPS_DIR)/build-properties-frontend-$(WEBUI_TARGET): FORCE | src/frontend/package.json
	@mkdir -p $(STAMPS_DIR)
	@echo "$(FRONTEND_BUILD_PROPERTIES)" | cmp -s - $@ || echo "$(FRONTEND_BUILD_PROPERTIES)" > $@

$(FRONTEND_DIR)/index.html: $(STAMPS_DIR)/download-frontend $(FRONTEND_SOURCES) $(STAMPS_DIR)/build-properties-frontend-$(WEBUI_TARGET)
	cd src/frontend && WEBUI_TARGET="$(WEBUI_TARGET)" bun run build --outDir "$(abspath $(FRONTEND_DIR))"
	$(MAKE) -C src/frontend set-version OUT_DIR="$(abspath $(FRONTEND_DIR))"

rebuild_frontend:
	@rm -f "$(STAMPS_DIR)/build-properties-frontend-$(WEBUI_TARGET)"
	$(MAKE) build_frontend
endif

# Packaging

define _copy_files
	if [ -d $(1)/_ipk/control ]; then mkdir -p $(IPK_CONTROL_DIR); cp -r $(1)/_ipk/control/* $(IPK_CONTROL_DIR); fi
	if [ -d $(1)/_apk ]; then mkdir -p $(APK_DIR); cp -r $(1)/_apk/* $(APK_DIR); fi
	if [ -d $(1)/bin ]; then mkdir -p $(BIN_DIR); cp -r $(1)/bin/* $(BIN_DIR); fi
	if [ -d $(1)/etc ]; then mkdir -p $(ETC_DIR); cp -r $(1)/etc/* $(ETC_DIR); fi
	if [ -d $(1)/lib ]; then mkdir -p $(LIB_DIR); cp -r $(1)/lib/* $(LIB_DIR); fi
	if [ -d $(1)/usr/share ]; then mkdir -p $(USRSHARE_DIR); cp -r $(1)/usr/share/* $(USRSHARE_DIR); fi
	if [ -d $(1)/var/lib/magitrickle ]; then mkdir -p $(STATE_DIR); cp -r $(1)/var/lib/magitrickle/* $(STATE_DIR); fi
endef

prepare_files: build
	rm -rf "$(ROOT_DIR)"
	mkdir -p "$(BIN_DIR)"
	cp "$(COMPILE_DIR)/magitrickled" "$(BIN_DIR)/magitrickled"
	mkdir -p "$(USRSHARE_DIR)/magitrickle/skins/default"
	cp -r "$(FRONTEND_DIR)"/* "$(USRSHARE_DIR)/magitrickle/skins/default"
	$(call _copy_files,./files/common)
	$(if $(filter entware,$(PLATFORM)), $(call _copy_files,./files/entware))
	$(if $(filter entware,$(PLATFORM)), $(if $(filter %_kn,$(TARGET)), $(call _copy_files,./files/entware_kn)))
	$(if $(filter openwrt,$(PLATFORM)), $(call _copy_files,./files/openwrt))

$(BUILD_KEY_APK_SEC):
	openssl ecparam -name prime256v1 -genkey -noout -out $(BUILD_KEY_APK_SEC)

$(BUILD_KEY_APK_PUB): $(BUILD_KEY_APK_SEC)
	openssl ec -in $(BUILD_KEY_APK_SEC) -pubout > $(BUILD_KEY_APK_PUB)

package:
ifeq ($(PLATFORM),openwrt)
	$(MAKE) package_ipk
	$(MAKE) package_apk
endif
ifeq ($(PLATFORM),entware)
	$(MAKE) package_ipk
endif

package_ipk: prepare_files
	mkdir -p "$(IPK_DIR)"
	echo '2.0' > $(IPK_DIR)/debian-binary

	mkdir -p $(IPK_CONTROL_DIR)
	echo 'Package: $(PKG_NAME)' > $(IPK_CONTROL_DIR)/control
	echo 'Version: $(PKG_VERSION)-$(PKG_REVISION)' >> $(IPK_CONTROL_DIR)/control
	echo 'Architecture: $(TARGET)' >> $(IPK_CONTROL_DIR)/control
	echo 'License: $(PKG_LICENSE)' >> $(IPK_CONTROL_DIR)/control
	echo 'URL: $(PKG_URL)' >> $(IPK_CONTROL_DIR)/control
	echo 'Maintainer: $(PKG_MAINTAINER)' >> $(IPK_CONTROL_DIR)/control
	echo 'Description: $(PKG_DESCRIPTION)' >> $(IPK_CONTROL_DIR)/control
	echo 'Section: net' >> $(IPK_CONTROL_DIR)/control
	echo 'Priority: optional' >> $(IPK_CONTROL_DIR)/control
	echo 'Conflicts: mt-c' >> $(IPK_CONTROL_DIR)/control
ifeq ($(PLATFORM),entware)
	@DEPS="libc, iptables, ca-bundle"; \
	if echo "$(TARGET)" | grep -q '_kn$$'; then \
		DEPS="$$DEPS, socat"; \
	fi; \
	echo "Depends: $$DEPS" >> $(IPK_CONTROL_DIR)/control
endif
ifeq ($(PLATFORM),openwrt)
	echo "Depends: libc, ca-bundle, iptables-nft, iptables-mod-conntrack-extra, iptables-mod-ipopt, kmod-ipt-nat, kmod-ipt-ipset, ip6tables-nft" >> $(IPK_CONTROL_DIR)/control
endif

	tar -C "$(IPK_CONTROL_DIR)" -czvf "$(IPK_DIR)/control.tar.gz" --owner=0 --group=0 .
	# opkg applies directory modes to existing system paths such as /etc.
	find "$(ROOT_DIR)" -name "$(PKG_NAME)" -prune -o -type d -exec chmod 755 {} +
	tar -C "$(ROOT_DIR)" -czvf "$(IPK_DIR)/data.tar.gz" --owner=0 --group=0 .
	tar -C "$(IPK_DIR)" -czvf "$(BUILDS_DIR)/$(PKG_NAME)_$(PKG_VERSION)-$(PKG_REVISION)_$(UNIQUE_NAME).ipk" --owner=0 --group=0 ./debian-binary ./control.tar.gz ./data.tar.gz

package_apk: prepare_files $(BUILD_KEY_APK_SEC)
	rm -rf $(ROOT_APK_DIR)
	mkdir -p $(ROOT_APK_DIR)
	cp -r $(ROOT_DIR)/. $(ROOT_APK_DIR)/

	mkdir -p $(ROOT_APK_DIR)/lib/apk/packages
	if [ -f $(APK_DIR)/conffiles ]; then \
		cp $(APK_DIR)/conffiles $(ROOT_APK_DIR)/lib/apk/packages/$(PKG_NAME).conffiles; \
		for file in $$(cat $(ROOT_APK_DIR)/lib/apk/packages/$(PKG_NAME).conffiles); do \
			[ -f $(ROOT_APK_DIR)/$$file ] || continue; \
			csum=$$(sha256sum $(ROOT_APK_DIR)/$$file | cut -d' ' -f1); \
			echo "$$file $$csum" >> $(ROOT_APK_DIR)/lib/apk/packages/$(PKG_NAME).conffiles_static; \
		done; \
	fi
	(cd $(ROOT_APK_DIR) && find . -type f,l -printf "/%P\n") > $(ROOT_APK_DIR)/lib/apk/packages/$(PKG_NAME).list
	find "$(ROOT_APK_DIR)" -name "$(PKG_NAME)" -prune -o -type d -exec chmod 755 {} +

	$(ROOT_WRAP) apk mkpkg \
		-I "name:$(PKG_NAME)" \
		-I "version:$(PKG_VERSION_APK)-r$(PKG_REVISION)" \
		-I "description:$(PKG_DESCRIPTION)" \
		-I "arch:$(TARGET)" \
		-I "license:$(PKG_LICENSE)" \
		-I "origin:feeds/packages/feeds/magitrickle/net/$(PKG_NAME)" \
		-I "maintainer:$(PKG_MAINTAINER)" \
		-I "url:$(PKG_URL)" \
		-I "provider-priority:100" \
		-I "depends:libc ca-bundle iptables-nft iptables-mod-conntrack-extra iptables-mod-ipopt kmod-ipt-nat kmod-ipt-ipset ip6tables-nft !mt-c" \
		-s "post-install:$(APK_DIR)/post-install.sh" \
		-s "pre-deinstall:$(APK_DIR)/pre-deinstall.sh" \
		-s "post-upgrade:$(APK_DIR)/post-upgrade.sh" \
		-F "$(ROOT_APK_DIR)" \
		-o "$(BUILDS_DIR)/$(PKG_NAME)_$(PKG_VERSION_APK)-r$(PKG_REVISION)_$(UNIQUE_NAME).apk" \
		--sign "$(BUILD_KEY_APK_SEC)"

FORCE:
