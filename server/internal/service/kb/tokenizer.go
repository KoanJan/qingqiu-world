package kb

import (
	"bufio"
	_ "embed"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

const cl100kVocabularyURL = "https://openaipublic.blob.core.windows.net/encodings/cl100k_base.tiktoken"

//go:embed assets/cl100k_base.tiktoken
var cl100kVocabulary string

// All KB workers share the tokenizer so the bundled vocabulary is parsed once.
var loadTokenizer = sync.OnceValues(func() (*tiktoken.Tiktoken, error) {
	tiktoken.SetBpeLoader(bundledVocabularyLoader{})
	return tiktoken.GetEncoding(tiktoken.MODEL_CL100K_BASE)
})

type bundledVocabularyLoader struct{}

// LoadTiktokenBpe resolves the library's vocabulary request from the binary.
func (bundledVocabularyLoader) LoadTiktokenBpe(source string) (map[string]int, error) {
	if source != cl100kVocabularyURL {
		return nil, fmt.Errorf("tokenizer vocabulary %q is not bundled", source)
	}

	ranks := make(map[string]int)
	lines := bufio.NewScanner(strings.NewReader(cl100kVocabulary))
	for line := 1; lines.Scan(); line++ {
		encoded, rankText, ok := strings.Cut(lines.Text(), " ")
		if !ok || encoded == "" {
			return nil, fmt.Errorf("invalid cl100k_base vocabulary entry on line %d", line)
		}
		token, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode cl100k_base token on line %d: %w", line, err)
		}
		rank, err := strconv.Atoi(rankText)
		if err != nil || rank < 0 {
			return nil, fmt.Errorf("invalid cl100k_base vocabulary rank on line %d", line)
		}
		ranks[string(token)] = rank
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("read bundled cl100k_base vocabulary: %w", err)
	}
	if len(ranks) == 0 {
		return nil, fmt.Errorf("bundled cl100k_base vocabulary is empty")
	}
	return ranks, nil
}
