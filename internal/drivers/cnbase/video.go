package cnbase

import "strconv"

// QualityLabel 按画面高度给清晰度起名（“1080P”“4K”）；不知道高度时用网盘自己的叫法。
func QualityLabel(height int, fallback string) string {
	switch {
	case height >= 2000:
		return "4K"
	case height >= 1400:
		return "2K"
	case height > 0:
		return strconv.Itoa(height) + "P"
	}
	return fallback
}
