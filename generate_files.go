package main

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

type fileGeneration struct {
	base, realBase, destination string
	inputs                      map[string]generationInput
}

type generationInput struct {
	relative string
	info     fs.FileInfo
}

type markdownOutput struct {
	path, input string
	doc         analysis
	existing    fs.FileInfo
	reservation bool
}

func newFileGeneration(opts options) (*fileGeneration, error) {
	base := opts.baseDir
	if base == "" {
		base = "."
	}
	absolute, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return nil, fmt.Errorf("base directory %q: %w", base, err)
	}
	realBase, err = filepath.Abs(realBase)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(realBase)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("base directory %q is not a directory", base)
	}
	return &fileGeneration{absolute, realBase, opts.outputDir, make(map[string]generationInput)}, nil
}

func pathBelow(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	return rel, err == nil && rel != "." && filepath.IsLocal(rel)
}

func (g *fileGeneration) readInput(name string) ([]byte, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	relative, inside := pathBelow(g.base, absolute)
	if !inside {
		return nil, fmt.Errorf("input is outside the base directory")
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return nil, err
	}
	if _, inside := pathBelow(g.realBase, resolved); !inside {
		return nil, fmt.Errorf("input resolves outside the base directory")
	}
	file, err := os.Open(resolved)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	if err == nil {
		g.inputs[name] = generationInput{relative, info}
	}
	return data, err
}

// resolveOutputRoot resolves the existing prefix, including links, without
// creating anything. A dangling link is an error even if there are no outputs.
func resolveOutputRoot(path string) (string, bool, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", false, err
	}
	return resolveOutputDirectory(path)
}

func resolveOutputDirectory(path string) (string, bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) && filepath.Dir(path) != path {
		parent, _, err := resolveOutputDirectory(filepath.Dir(path))
		if err != nil {
			return "", false, err
		}
		return filepath.Join(parent, filepath.Base(path)), false, nil
	}
	if err != nil {
		return "", false, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", false, err
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("%s is not a directory", path)
	}
	return resolved, true, nil
}

func (g *fileGeneration) write(names []string, docs []analysis) (err error) {
	destination, exists, err := resolveOutputRoot(g.destination)
	if err != nil {
		return fmt.Errorf("output directory %q: %w", g.destination, err)
	}
	var outputs []markdownOutput
	paths := make(map[string]bool)
	for i, doc := range docs {
		if doc.fileDoc == nil && len(doc.functions) == 0 {
			continue
		}
		path := g.inputs[names[i]].relative + ".md"
		if paths[path] {
			return fmt.Errorf("output path collision at %q", path)
		}
		paths[path] = true
		outputs = append(outputs, markdownOutput{path: path, input: names[i], doc: doc})
	}
	for _, output := range outputs {
		for parent := filepath.Dir(output.path); parent != "."; parent = filepath.Dir(parent) {
			if paths[parent] {
				return fmt.Errorf("output path collision at %q", parent)
			}
		}
	}
	if len(outputs) == 0 {
		return nil
	}

	if !exists {
		if err := os.MkdirAll(destination, 0777); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()

	if exists {
		for i := range outputs {
			output := &outputs[i]
			if err := outputDirectories(root, filepath.Dir(output.path), false); err != nil {
				return err
			}
			output.existing, err = g.inspectOutput(root, output.path, outputs[:i])
			if err != nil {
				return err
			}
		}
	}

	defer func() {
		for _, output := range outputs {
			if output.reservation {
				err = errors.Join(err, root.Remove(output.path))
			}
		}
	}()
	// Create all parents before reserving missing names so aliases between
	// required directories and files are detected by the filesystem.
	for _, output := range outputs {
		if err := outputDirectories(root, filepath.Dir(output.path), true); err != nil {
			return err
		}
	}
	for i := range outputs {
		output := &outputs[i]
		if output.existing != nil {
			continue
		}
		file, err := root.OpenFile(output.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("output path collision at %q", output.path)
		}
		if err != nil {
			return err
		}
		output.reservation = true
		if err := file.Close(); err != nil {
			return err
		}
	}
	for i := range outputs {
		output := &outputs[i]
		if err := writeMarkdownFile(root, *output); err != nil {
			return fmt.Errorf("writing %q: %w", output.path, err)
		}
		output.reservation = false
	}
	return nil
}

func outputDirectories(root *os.Root, path string, create bool) error {
	if path == "." {
		return nil
	}
	if err := outputDirectories(root, filepath.Dir(path), create); err != nil {
		return err
	}
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil
		}
		err = root.Mkdir(path, 0777)
		if err == nil || errors.Is(err, fs.ErrExist) {
			info, err = root.Lstat(path)
		}
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("output path collision or symbolic link at %q", path)
	}
	return nil
}

func (g *fileGeneration) inspectOutput(root *os.Root, path string, previous []markdownOutput) (fs.FileInfo, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("output path %q is not a regular file", path)
	}
	for _, input := range g.inputs {
		if os.SameFile(info, input.info) {
			return nil, fmt.Errorf("output path %q collides with an input file", path)
		}
	}
	for _, output := range previous {
		if output.existing != nil && os.SameFile(info, output.existing) {
			same, err := sameOutputEntry(root, path, output.path)
			if err != nil {
				return nil, err
			}
			if same {
				return nil, fmt.Errorf("output path collision at %q", path)
			}
		}
	}
	return info, nil
}

func sameOutputEntry(root *os.Root, first, second string) (bool, error) {
	firstParent, err := root.Stat(filepath.Dir(first))
	if err != nil {
		return false, err
	}
	secondParent, err := root.Stat(filepath.Dir(second))
	if err != nil {
		return false, err
	}
	if !os.SameFile(firstParent, secondParent) {
		return false, nil
	}
	if filepath.Base(first) == filepath.Base(second) {
		return true, nil
	}
	// Two distinct directory entries may hard-link to the same inode.
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(filepath.Dir(first)))
	if err != nil {
		return false, err
	}
	firstFound, secondFound := false, false
	for _, entry := range entries {
		firstFound = firstFound || entry.Name() == filepath.Base(first)
		secondFound = secondFound || entry.Name() == filepath.Base(second)
	}
	return !firstFound || !secondFound, nil
}

func writeMarkdownFile(root *os.Root, output markdownOutput) (err error) {
	tempName := filepath.Join(filepath.Dir(output.path), ".shdox-"+rand.Text())
	file, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, root.Remove(tempName))
		}
	}()
	if output.existing != nil {
		if err := file.Chmod(output.existing.Mode().Perm()); err != nil {
			file.Close()
			return err
		}
	}
	writer := bufio.NewWriter(file)
	writeMarkdown(writer, output.input, output.doc.fileDoc, output.doc.functions, 1)
	if err := errors.Join(writer.Flush(), file.Close()); err != nil {
		return err
	}
	return root.Rename(tempName, output.path)
}
