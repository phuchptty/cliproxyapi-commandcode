package plugin

import (
	"crypto/sha256"
	"fmt"
)

type credential struct {
	Type            string `json:"type"`
	APIKey          string `json:"apiKey"`
	UserID          string `json:"userId"`
	UserName        string `json:"userName"`
	KeyName         string `json:"keyName"`
	AuthenticatedAt string `json:"authenticatedAt"`
}

func (c credential) valid() bool {
	return c.APIKey != "" && c.UserID != "" && c.UserName != "" && c.KeyName != ""
}
func auth(c credential, file string, raw []byte) object {
	if file == "" {
		digest := sha256.Sum256([]byte(c.UserID + "\x00" + c.KeyName))
		file = fmt.Sprintf("commandcode-%x.json", digest[:16])
	}
	return object{"Provider": provider, "ID": file, "FileName": file, "Label": c.UserName, "StorageJSON": raw, "Metadata": object{"type": provider}}
}
