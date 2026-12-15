package hub

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Entry is a file to be grouped.
type Entry struct {
	Path string
	Size int64
}

// Variant is one usable version of a model inside a repo, e.g. a quantization.
type Variant struct {
	Key    string   // stable id: the same for remote and cached files
	Label  string   // "Q4_K_M", "Full model"
	Format string   // "GGUF", "Safetensors", ...
	Kind   string   // "model", "vision" (an add-on for GGUF models), "extra"
	Paths  []string // files, weights first
	Size   int64
	Absent int // numbered parts that aren't in the list
}

var (
	shardRe = regexp.MustCompile(`-(\d{5})-of-(\d{5})$`)
	quantRe = regexp.MustCompile(`(?i)(?:^|[-_.])((?:(?:UD|AD|MXFP|i1)-)?(?:(?:IQ|TQ|Q)\dK?(?:_[A-Z0-9]+)*|BF16|FP?16|FP?32|FP8|MXFP\d\w*))$`)
	precRe  = regexp.MustCompile(`(?i)^(?:(?:bf|fp|nvfp|mxfp|int|uint|q|w)-?\d+.*|\d+-?bit.*|gptq.*|awq.*)$`)
)

func ext(p string) string { return strings.ToLower(path.Ext(p)) }

var weightFormats = map[string]string{
	".safetensors": "Safetensors", ".bin": "PyTorch", ".pt": "PyTorch", ".pth": "PyTorch", ".ckpt": "PyTorch",
	".h5": "TensorFlow", ".msgpack": "Flax", ".onnx": "ONNX", ".onnx_data": "ONNX", ".npz": "MLX", ".ot": "Rust",
	".tflite": "TFLite", ".litertlm": "LiteRT", ".nemo": "NeMo",
}

func topDir(p string) string {
	if i := strings.IndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// Group sorts the files of a repo into variants, smallest first. Every file
// ends up in at most one variant; leftovers go to an "Other files" group.
func Group(files []Entry) []Variant {
	byKey := map[string]*Variant{}
	var order []string
	parts := map[string]map[int]bool{}
	totals := map[string]int{}
	add := func(key, label, format, kind string, f Entry) {
		v := byKey[key]
		if v == nil {
			v = &Variant{Key: key, Label: label, Format: format, Kind: kind}
			byKey[key] = v
			order = append(order, key)
		}
		if weightFormats[ext(f.Path)] != "" || ext(f.Path) == ".gguf" {
			v.Paths = append([]string{f.Path}, v.Paths...)
		} else {
			v.Paths = append(v.Paths, f.Path)
		}
		v.Size += f.Size
		stem := strings.TrimSuffix(f.Path, path.Ext(f.Path))
		if m := shardRe.FindStringSubmatch(stem); m != nil {
			set := key + "\x00" + stem[:len(stem)-len(m[0])] + ext(f.Path)
			if parts[set] == nil {
				parts[set] = map[int]bool{}
			}
			i, _ := strconv.Atoi(m[1])
			totals[set], _ = strconv.Atoi(m[2])
			parts[set][i] = true
		}
	}

	var rest []Entry
	for _, f := range files {
		if ext(f.Path) != ".gguf" {
			rest = append(rest, f)
			continue
		}
		stem := shardRe.ReplaceAllString(strings.TrimSuffix(f.Path, path.Ext(f.Path)), "")
		base := path.Base(stem)
		low := strings.ToLower(base)
		label := base
		if m := quantRe.FindStringSubmatch(base); m != nil {
			label = strings.ToUpper(m[1])
		}
		switch {
		case strings.Contains(low, "mmproj"):
			add(stem, label, "GGUF", "vision", f)
		case strings.Contains(low, "imatrix"), strings.Contains(low, "lora"):
			add(stem, base, "GGUF", "extra", f)
		default:
			add(stem, label, "GGUF", "model", f)
		}
	}

	groupOthers(rest, len(order) > 0, add)

	out := make([]Variant, 0, len(order))
	for _, k := range order {
		v := *byKey[k]
		for set, have := range parts {
			if strings.HasPrefix(set, k+"\x00") {
				v.Absent += totals[set] - len(have)
			}
		}
		sort.SliceStable(v.Paths, func(i, j int) bool {
			a, b := weightFormats[ext(v.Paths[i])] != "", weightFormats[ext(v.Paths[j])] != ""
			if a != b {
				return a
			}
			return v.Paths[i] < v.Paths[j]
		})
		out = append(out, v)
	}
	// The same quantization can exist twice, usually in a subfolder: name the
	// folder, or the file when that isn't enough.
	for _, name := range []func(Variant) string{
		func(v Variant) string {
			if dir := path.Dir(v.Key); dir != "." {
				return v.Label + " in " + dir
			}
			return v.Label
		},
		func(v Variant) string { return path.Base(v.Key) },
	} {
		count := map[string]int{}
		for _, v := range out {
			count[v.Kind+v.Label]++
		}
		for i, v := range out {
			if v.Format == "GGUF" && count[v.Kind+v.Label] > 1 {
				out[i].Label = name(v)
			}
		}
	}
	rank := map[string]int{"model": 0, "vision": 1, "extra": 2}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := rank[out[i].Kind], rank[out[j].Kind]; a != b {
			return a < b
		}
		return out[i].Size < out[j].Size
	})
	return out
}

func groupOthers(files []Entry, hasGGUF bool, add func(key, label, format, kind string, f Entry)) {
	rootWeights := map[string]bool{}
	dirWeights := map[string]bool{}
	dirConfig := map[string]bool{}
	diffusers := false
	for _, f := range files {
		dir, format := topDir(f.Path), weightFormats[ext(f.Path)]
		switch {
		case f.Path == "model_index.json":
			diffusers = true
		case dir == "" && format != "":
			rootWeights[format] = true
		case format != "":
			dirWeights[dir] = true
		case dir != "" && f.Path == dir+"/config.json":
			dirConfig[dir] = true
		}
	}
	// A subfolder is a version of its own (fp8/, 4bit/) rather than a component
	// (vae/) if its name says so or the root holds no model itself.
	own := map[string]bool{}
	for dir := range dirWeights {
		own[dir] = !diffusers && (precRe.MatchString(dir) || len(rootWeights) == 0 && dirConfig[dir])
	}
	main := ""
	for _, format := range []string{"Safetensors", "PyTorch", "MLX", "ONNX", "TensorFlow", "Flax"} {
		if rootWeights[format] {
			main = format
			break
		}
	}
	hasMain := main != "" || diffusers
	if main == "" {
		main = "Safetensors"
		for _, f := range files {
			if format := weightFormats[ext(f.Path)]; format != "" && !own[topDir(f.Path)] {
				main, hasMain = format, true
				if format == "Safetensors" {
					break
				}
			}
		}
	}
	for _, f := range files {
		dir, format := topDir(f.Path), weightFormats[ext(f.Path)]
		switch {
		case own[dir]:
			add("dir:"+dir, dir, "Safetensors", "model", f)
		case format != "" && format != main && !diffusers:
			add("alt:"+format, format+" weights", format, "extra", f)
		case hasMain:
			add("main", "Full model", main, "model", f)
		case !hasGGUF && len(own) == 0:
			add("main", "All files", "Files", "model", f)
		default:
			add("other", "Other files", "Files", "extra", f)
		}
	}
}
