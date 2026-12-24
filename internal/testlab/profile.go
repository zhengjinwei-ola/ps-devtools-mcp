package testlab

import "fmt"

type Profile struct {
	Platform string `json:"platform"`
	Language string `json:"language"`
}

// Profiles exposes combinations verified by the existing mobile adapter.
func Profiles() []Profile { return []Profile{{Platform: "ios", Language: "zh_cn"}} }

type AlreadyRecorded struct {
	Seq int `json:"seq"`
}

func (e AlreadyRecorded) Error() string { return fmt.Sprintf("already_recorded (seq %d)", e.Seq) }
