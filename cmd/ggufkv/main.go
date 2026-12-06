package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/ollama/ollama/fs/gguf"
)

func main() {
	m, err := gguf.ReadFileMetadata(os.Args[1], -1)
	if err != nil {
		fmt.Fprintln(os.Stderr, "meta error:", err)
	}
	fmt.Println("arch:", m.Architecture(), "kind:", m.Kind(), "filetype:", m.FileType())
	vals := m.Values()
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	for _, k := range keys {
		if strings.Contains(k, "nextn") || strings.Contains(k, "block") || strings.Contains(k, "layers") || strings.Contains(k, "file_type") || strings.Contains(k, "context") {
			v := fmt.Sprint(vals[k])
			if len(v) > 120 {
				v = v[:120] + "..."
			}
			fmt.Printf("%s = %s\n", k, v)
		}
	}
	n := 0
	for _, t := range m.TensorInfos() {
		if strings.HasPrefix(t.Name, "mtp.") || strings.Contains(t.Name, "nextn") || strings.Contains(t.Name, "hc_head") {
			n++
			fmt.Println("T:", t.Name)
		}
	}
	fmt.Println("mtp/nextn tensors:", n, "of", m.NumTensors())
}
