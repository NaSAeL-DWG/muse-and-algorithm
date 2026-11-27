package transport

import (
	"errors"
	"net"
	"os"
	"strings"
)

// TrustedProxiesFromEnv 校验显式配置的可信代理地址，空配置使用直连地址。
func TrustedProxiesFromEnv() ([]string, error) {
	raw := strings.TrimSpace(os.Getenv("GALLERY_TRUSTED_PROXIES"))
	if raw == "" {
		return nil, nil
	}
	proxies := strings.Split(raw, ",")
	for i, value := range proxies {
		value = strings.TrimSpace(value)
		if net.ParseIP(value) == nil {
			_, network, err := net.ParseCIDR(value)
			if err != nil {
				return nil, errors.New("TRUSTED_PROXIES_INVALID")
			}
			ones, _ := network.Mask.Size()
			if ones == 0 {
				return nil, errors.New("TRUSTED_PROXIES_INVALID")
			}
		}
		proxies[i] = value
	}
	return proxies, nil
}
