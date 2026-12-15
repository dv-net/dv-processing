#!/bin/sh

echo "Executing preinstall script"

# dv-processing 0.10 and newer signs only through dv-signer and does not start without
# it. An installation without dv-signer is upgraded by the DV installer: it installs
# dv-signer, makes a backup, connects dv-processing and moves the owners. An update from
# the admin panel (dv-updater), apt or yum would leave dv-processing stopped, so it is
# refused here, before anything is changed: the installed version keeps working.
processing_dir=/home/dv/processing
# Exists while the DV installer updates the package.
installer_hold=/run/systemd/system/dv-processing.service.d/dv-installer.conf

# The signer address in the config (signer.addr) or in the environment of the unit.
signer_configured() {
  addr=$(awk '
      /^[^ \t#]/ { inside = ($1 == "signer:") }
      inside && $1 == "addr:" && $2 !~ /^#/ { print $2; exit }
    ' "${processing_dir}/config.yaml" 2>/dev/null | tr -d "\"'")
  [ -n "$addr" ] ||
    systemctl show -p Environment dv-processing.service 2>/dev/null | grep -q 'PROCESSING_SIGNER_ADDR='
}

if [ -e "${processing_dir}/dv-processing" ] && [ -e "${processing_dir}/config.yaml" ] &&
  [ ! -e "$installer_hold" ] && [ -z "${DV_PROCESSING_FORCE_UPGRADE:-}" ] &&
  ! signer_configured; then
  cat >&2 <<'EOF'

dv-processing was NOT updated: the installed version keeps working.

From 0.10 on dv-processing signs transactions only through dv-signer, and this
installation has no dv-signer yet. Upgrade it with the DV installer on this host,
in a terminal (it installs dv-signer, makes a backup and moves the owners):

  sudo bash -c "$(curl -fsSL https://dv.net/sh/install/install.sh)"

EOF
  exit 1
fi

if systemctl list-unit-files | grep "dv-processing.service"
 then
   systemctl stop dv-processing.service
fi

echo "Preinstall script done"
