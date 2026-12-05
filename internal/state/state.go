// Package state は spend キャッシュとセッションごとの警告済みフラグを
// os.UserCacheDir()/monban/state.json に保存する。
package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
)

// State は state.json の内容。
type State struct {
	Budget *BudgetCache         `json:"budget,omitempty"`
	Warned map[string]time.Time `json:"warned,omitempty"`
}

// BudgetCache は /key/info の結果のキャッシュ。
type BudgetCache struct {
	// Key は接続先とキーの識別子。設定が変わったらキャッシュを使わない。
	Key       string    `json:"key"`
	FetchedAt time.Time `json:"fetched_at"`
	litellm.KeyInfo
}

// Store は state.json の読み書きを行う。
type Store struct {
	Path string
}

// DefaultPath は state.json の標準パス。
func DefaultPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "monban", "state.json"), nil
}

// Load は state を読む。ファイルが無い・壊れている場合は空の State を返す。
func (s Store) Load() State {
	var st State
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return st
	}
	if json.Unmarshal(data, &st) != nil {
		return State{}
	}
	return st
}

// Update は最新の state を読み直してから fn で変更し、アトミックに書き戻す。
// 複数のフックプロセスが並行して動くため、読み直しで競合の窓を狭める。
func (s Store) Update(fn func(*State)) error {
	st := s.Load()
	fn(&st)
	return s.save(st)
}

func (s Store) save(st State) error {
	if s.Path == "" {
		return errors.New("state path is empty")
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".state-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
