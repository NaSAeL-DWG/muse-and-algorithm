#!/usr/bin/env bash
set -euo pipefail
umask 077

# 首次安装独立测试节点；已有部署由运维人员先检查并制作恢复快照。
if [[ "${EUID}" -ne 0 || "$#" -ne 1 ]]; then
  printf 'Usage: sudo bash install-domestic.sh /home/ubuntu/.salon-trial-deploy-TIMESTAMP\n' >&2
  exit 1
fi

stage_dir="$(realpath -- "$1")"
case "$stage_dir" in
  /home/ubuntu/.salon-trial-deploy-*) ;;
  *) printf 'Unexpected staging directory\n' >&2; exit 1 ;;
esac

for name in server domestic.env BUILDINFO salon-trial-domestic.service; do
  if [[ ! -f "$stage_dir/$name" || -L "$stage_dir/$name" ]]; then
    printf 'Missing regular deployment input: %s\n' "$name" >&2
    exit 1
  fi
done

app_dir=/opt/salon-trial/domestic-node
data_dir=/var/lib/salon-trial-domestic
env_file=/etc/salon-trial/domestic.env
unit_file=/etc/systemd/system/salon-trial-domestic.service
service_user=salon-trial-domestic

# 固定目标路径并拒绝覆盖现有应用、秘密文件和服务。
for target in "$app_dir" "$data_dir" "$env_file" "$unit_file"; do
  if [[ -e "$target" || -L "$target" ]]; then
    printf 'Target already exists: %s\n' "$target" >&2
    exit 1
  fi
done
if id "$service_user" >/dev/null 2>&1; then
  printf 'Service account already exists; inspect before installation\n' >&2
  exit 1
fi
if ss -Hltn | awk '{print $4}' | grep -Eq ':(8092|8093)$'; then
  printf 'A required loopback port is occupied\n' >&2
  exit 1
fi

useradd --system --user-group --home-dir "$data_dir" --shell /usr/sbin/nologin "$service_user"
install -d -o root -g root -m 0755 /opt/salon-trial "$app_dir" "$app_dir/bin"
install -d -o root -g root -m 0700 /etc/salon-trial
install -d -o "$service_user" -g "$service_user" -m 0700 "$data_dir"
install -o root -g root -m 0755 "$stage_dir/server" "$app_dir/bin/server"
install -o root -g root -m 0644 "$stage_dir/BUILDINFO" "$app_dir/BUILDINFO"
install -o root -g root -m 0644 "$stage_dir/salon-trial-domestic.service" "$unit_file"

# 移动上传的环境文件，服务器上仅保留受限读取的正式配置。
mv -- "$stage_dir/domestic.env" "$env_file"
chown root:root "$env_file"
chmod 0600 "$env_file"
systemd-analyze verify "$unit_file"
systemctl daemon-reload
systemctl enable --now salon-trial-domestic.service
systemctl is-active --quiet salon-trial-domestic.service
printf 'Domestic trial service installed and active\n'
