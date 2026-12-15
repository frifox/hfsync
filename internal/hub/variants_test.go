package hub

import (
	"fmt"
	"strings"
	"testing"
)

func TestGroup(t *testing.T) {
	for _, tc := range []struct{ name, files, want string }{
		{"gguf", "README.md m-UD-Q4_K_XL.gguf m-Q8_0-00001-of-00002.gguf Q8/x-BF16.gguf mmproj-m-F16.gguf",
			"model UD-Q4_K_XL 1 0|model BF16 1 0|model Q8_0 1 1|vision F16 1 0|extra Other files 1 0"},
		{"transformers", "config.json model-00001-of-00002.safetensors model-00002-of-00002.safetensors model-q4k.gguf pytorch_model.bin",
			"model Q4K 1 0|model Full model 3 0|extra PyTorch weights 1 0"},
		{"precision folders", "README.md a-Q4_K_M.gguf bf16/config.json bf16/m.safetensors fp8/config.json fp8/m.safetensors",
			"model Q4_K_M 1 0|model bf16 2 0|model fp8 2 0|extra Other files 1 0"},
		{"component folder", "config.json model.safetensors speech_tokenizer/config.json speech_tokenizer/model.safetensors",
			"model Full model 4 0"},
		{"diffusers", "model_index.json unet/config.json unet/d.safetensors vae/config.json vae/d.safetensors",
			"model Full model 5 0"},
		{"same quant twice", "m-Q4_K_M.gguf re/m-Q4_K_M.gguf", "model Q4_K_M 1 0|model Q4_K_M in re 1 0"}, {"two models", "a-Q4_K_M.gguf b-Q4_K_M.gguf", "model a-Q4_K_M 1 0|model b-Q4_K_M 1 0"},
	} {
		var in []Entry
		for _, p := range strings.Fields(tc.files) {
			in = append(in, Entry{p, int64(1)})
		}
		var got []string
		n := 0
		for _, v := range Group(in) {
			got = append(got, fmt.Sprintf("%s %s %d %d", v.Kind, v.Label, len(v.Paths), v.Absent))
			n += len(v.Paths)
		}
		if n != len(in) {
			t.Errorf("%s: %d of %d files grouped", tc.name, n, len(in))
		}
		for _, w := range strings.Split(tc.want, "|") {
			if !strings.Contains("|"+strings.Join(got, "|")+"|", "|"+w+"|") {
				t.Errorf("%s: missing %q in %q", tc.name, w, got)
			}
		}
	}
}
