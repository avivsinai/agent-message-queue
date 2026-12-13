package workspace

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
)

// worktreeIdentity recomputes the selected on-disk population and matches the
// actual index against the recorded tree identities without writing objects.
func worktreeIdentity(ctx context.Context, path, priorIndex, finalIndex string) (string, string, error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return "absent", "absent", nil
	} else if err != nil {
		return "", "", err
	}
	head, err := runZapGit(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return "", "", zapRefuse("REPAIR_REQUIRED", "cannot resolve worktree HEAD: %v", err)
	}
	entry := ZapWorktreeEntry{HeadOID: strings.TrimSpace(head.String())}
	if err := zapCollectFiles(ctx, path, &entry); err != nil {
		return "", "", err
	}
	content, err := DigestWorktreeFiles(entry)
	if err != nil {
		return "", "", err
	}
	for _, index := range []string{priorIndex, finalIndex} {
		if index != "" && index != "absent" {
			matches, err := indexMatchesTree(ctx, path, index)
			if err != nil {
				return "", "", err
			}
			if matches {
				return content, index, nil
			}
		}
	}
	return content, "", nil
}

func indexMatchesTree(ctx context.Context, worktree, tree string) (bool, error) {
	index, err := runZapGit(ctx, worktree, "ls-files", "--stage", "-z")
	if err != nil {
		return false, err
	}
	treeEntries, err := runZapGit(ctx, worktree, "ls-tree", "-r", "-z", tree)
	if err != nil {
		return false, err
	}
	canonical := func(raw string, indexFormat bool) ([]string, error) {
		var result []string
		for _, field := range strings.Split(raw, "\x00") {
			if field == "" {
				continue
			}
			meta, path, ok := strings.Cut(field, "\t")
			if !ok {
				return nil, errors.New("invalid Git index or tree entry")
			}
			fields := strings.Fields(meta)
			if indexFormat {
				if len(fields) != 3 || fields[2] != "0" {
					return nil, errors.New("conflicted index entries are not portable")
				}
				result = append(result, fields[0]+" "+fields[1]+" "+path)
			} else {
				if len(fields) != 3 {
					return nil, errors.New("invalid Git tree entry")
				}
				result = append(result, fields[0]+" "+fields[2]+" "+path)
			}
		}
		sort.Strings(result)
		return result, nil
	}
	left, err := canonical(index.String(), true)
	if err != nil {
		return false, err
	}
	right, err := canonical(treeEntries.String(), false)
	if err != nil {
		return false, err
	}
	return strings.Join(left, "\x00") == strings.Join(right, "\x00"), nil
}
