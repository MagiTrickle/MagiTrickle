#!/bin/sh
export PKG_UPGRADE=1
[ "${IPKG_NO_SCRIPT}" = "1" ] && exit 0
[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0
. ${IPKG_INSTROOT}/lib/functions.sh
export root="${IPKG_INSTROOT}"
export pkgname="magitrickle"
add_group_and_user
# default_postinst calls start, which leaves an unchanged procd instance running.
if [ -z "$IPKG_INSTROOT" ] && /etc/init.d/magitrickle running; then
	/etc/init.d/magitrickle stop
fi
default_postinst
