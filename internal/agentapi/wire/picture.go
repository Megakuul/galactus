package wire

import "net/http"

// PictureExt returns the file extension of a picture browsers and Discord
// show, going by its content, or "" for anything else. SVG is not among them:
// it is a document.
func PictureExt(data []byte) string {
	switch http.DetectContentType(data) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	}
	return ""
}
