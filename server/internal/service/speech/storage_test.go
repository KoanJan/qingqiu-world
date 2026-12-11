package speech

import (
	"path/filepath"
	"testing"

	"qingqiu-world-server/internal/config"
)

func TestResolveStoredAudioLocalizesCurrentAndLegacyPaths(t *testing.T) {
	settings := config.Get()
	previous := settings.DataRoot
	settings.DataRoot = t.TempDir()
	t.Cleanup(func() { settings.DataRoot = previous })

	want := filepath.Join(settings.DataRoot, "speech", "samples", "42", "voice.wav")
	for _, stored := range []string{"samples/42/voice.wav", `samples\42\voice.wav`} {
		got, err := ResolveStoredAudio(stored)
		if err != nil || got != want {
			t.Errorf("resolve %q = %q, %v; want %q", stored, got, err, want)
		}
	}
}
