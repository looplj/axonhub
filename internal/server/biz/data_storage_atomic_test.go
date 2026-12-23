// 职责: 验证外置文件系统存储的原子写入、覆盖及失败清理行为。
// 关联文件:
//
//	internal/server/biz/data_storage.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//	.agents/rules/biz-services.md
//
// 注意事项:
//
//	仅覆盖 TypeFs 路径，不改变 WebDAV、GCS 与 S3 的写入语义。
package biz

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
)

type atomicTestFS struct {
	afero.Fs

	openFile func(string, int, os.FileMode) (afero.File, error)
	rename   func(string, string) error
}

func (f *atomicTestFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.openFile != nil {
		return f.openFile(name, flag, perm)
	}

	return f.Fs.OpenFile(name, flag, perm)
}

func (f *atomicTestFS) Rename(oldname, newname string) error {
	if f.rename != nil {
		return f.rename(oldname, newname)
	}

	return f.Fs.Rename(oldname, newname)
}

type atomicTestFile struct {
	afero.File

	write    func([]byte) (int, error)
	closeErr error
}

func (f *atomicTestFile) Write(p []byte) (int, error) {
	if f.write != nil {
		return f.write(p)
	}

	return f.File.Write(p)
}

func (f *atomicTestFile) WriteString(s string) (int, error) {
	return f.Write([]byte(s))
}

func (f *atomicTestFile) Close() error {
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}

	return err
}

type failingAtomicReader struct {
	data []byte
	err  error
}

func (r *failingAtomicReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}

	n := copy(p, r.data)
	r.data = r.data[n:]

	return n, nil
}

func newAtomicDataStorage(fs afero.Fs) (*DataStorageService, *ent.DataStorage) {
	const storageID = 42

	service := &DataStorageService{
		fsCache: map[int]afero.Fs{storageID: fs},
	}
	ds := &ent.DataStorage{
		ID:   storageID,
		Type: datastorage.TypeFs,
	}

	return service, ds
}

func wrapAtomicTempFile(fs afero.Fs, wrap func(afero.File) afero.File) afero.Fs {
	return &atomicTestFS{
		Fs: fs,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			f, err := fs.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}

			if strings.HasPrefix(filepath.Base(name), atomicWriteTempPrefix) {
				return wrap(f), nil
			}

			return f, nil
		},
	}
}

func seedAtomicTarget(t *testing.T, fs afero.Fs, key, content string) {
	t.Helper()

	require.NoError(t, fs.MkdirAll(filepath.Dir(key), 0o777))
	require.NoError(t, afero.WriteFile(fs, key, []byte(content), 0o777))
}

func atomicTestFileSystems(t *testing.T) map[string]func(t *testing.T) (afero.Fs, string) {
	t.Helper()

	return map[string]func(t *testing.T) (afero.Fs, string){
		"memmap": func(t *testing.T) (afero.Fs, string) {
			t.Helper()

			return afero.NewMemMapFs(), ""
		},
		"osfs": func(t *testing.T) (afero.Fs, string) {
			t.Helper()

			return afero.NewBasePathFs(afero.NewOsFs(), t.TempDir()), ""
		},
	}
}

func requireAtomicTarget(t *testing.T, fs afero.Fs, key, content string) {
	t.Helper()

	got, err := afero.ReadFile(fs, key)
	require.NoError(t, err)
	require.Equal(t, content, string(got))
}

func requireNoAtomicTempFiles(t *testing.T, fs afero.Fs) {
	t.Helper()

	var leftovers []string
	err := afero.Walk(fs, ".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if !info.IsDir() && strings.HasPrefix(info.Name(), atomicWriteTempPrefix) {
			leftovers = append(leftovers, path)
		}

		return nil
	})
	require.NoError(t, err)
	require.Empty(t, leftovers)
}

func TestDataStorageSaveDataAtomicWriteAndOverwrite(t *testing.T) {
	baseFS := afero.NewMemMapFs()
	var openedName string
	var openedFlag int
	var renamedFrom, renamedTo string

	fs := &atomicTestFS{
		Fs: baseFS,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			openedName = name
			openedFlag = flag

			return baseFS.OpenFile(name, flag, perm)
		},
		rename: func(oldname, newname string) error {
			renamedFrom = oldname
			renamedTo = newname

			return baseFS.Rename(oldname, newname)
		},
	}
	service, ds := newAtomicDataStorage(fs)
	key := "nested/result.bin"

	require.NoError(t, service.SaveData(context.Background(), ds, key, []byte("first")))
	requireAtomicTarget(t, baseFS, key, "first")
	requireNoAtomicTempFiles(t, baseFS)

	require.Equal(t, filepath.Dir(key), filepath.Dir(openedName))
	require.True(t, strings.HasPrefix(filepath.Base(openedName), atomicWriteTempPrefix))
	require.Equal(t, os.O_WRONLY|os.O_CREATE|os.O_EXCL, openedFlag)
	require.Equal(t, openedName, renamedFrom)
	require.Equal(t, filepath.FromSlash(key), renamedTo)

	require.NoError(t, service.SaveData(context.Background(), ds, key, []byte("second")))
	requireAtomicTarget(t, baseFS, key, "second")
	requireNoAtomicTempFiles(t, baseFS)
}

func TestDataStorageSaveDataFromReaderAtomicWriteAndOverwrite(t *testing.T) {
	fs := afero.NewMemMapFs()
	service, ds := newAtomicDataStorage(fs)
	key := "nested/stream.bin"

	savedKey, written, err := service.SaveDataFromReader(
		context.Background(),
		ds,
		key,
		strings.NewReader("first stream"),
	)
	require.NoError(t, err)
	require.Equal(t, filepath.FromSlash(key), savedKey)
	require.Equal(t, int64(len("first stream")), written)
	requireAtomicTarget(t, fs, key, "first stream")
	requireNoAtomicTempFiles(t, fs)

	savedKey, written, err = service.SaveDataFromReader(
		context.Background(),
		ds,
		key,
		strings.NewReader("replacement"),
	)
	require.NoError(t, err)
	require.Equal(t, filepath.FromSlash(key), savedKey)
	require.Equal(t, int64(len("replacement")), written)
	requireAtomicTarget(t, fs, key, "replacement")
	requireNoAtomicTempFiles(t, fs)
}

func TestDataStorageSaveDataAtomicLongFilename(t *testing.T) {
	longName := strings.Repeat("a", 240)

	for fsName, newFS := range atomicTestFileSystems(t) {
		t.Run(fsName, func(t *testing.T) {
			baseFS, root := newFS(t)
			var openedName string
			fs := &atomicTestFS{
				Fs: baseFS,
				openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
					openedName = name

					return baseFS.OpenFile(name, flag, perm)
				},
			}
			service, ds := newAtomicDataStorage(fs)
			key := filepath.Join(root, "nested", longName)

			require.NoError(t, service.SaveData(context.Background(), ds, key, []byte("first")))
			requireAtomicTarget(t, baseFS, key, "first")
			requireNoAtomicTempFiles(t, baseFS)

			require.Equal(t, filepath.Dir(key), filepath.Dir(openedName))
			tempBase := filepath.Base(openedName)
			require.True(t, strings.HasPrefix(tempBase, atomicWriteTempPrefix))
			require.GreaterOrEqual(t, len(tempBase), len(atomicWriteTempPrefix)+16)
			require.LessOrEqual(t, len(tempBase), len(atomicWriteTempPrefix)+32)
			require.NotContains(t, tempBase, longName)

			require.NoError(t, service.SaveData(context.Background(), ds, key, []byte("second")))
			requireAtomicTarget(t, baseFS, key, "second")
			requireNoAtomicTempFiles(t, baseFS)
		})
	}
}

func TestDataStorageSaveDataAtomicOverwritePreservesPermissions(t *testing.T) {
	perms := []os.FileMode{0o600, 0o640, 0o664}

	for fsName, newFS := range atomicTestFileSystems(t) {
		// Windows os.Chmod only toggles the read-only bit, so a writable file
		// is commonly reported as 0666 there. Compare exact Unix permission
		// bits only for non-Windows OsFs; MemMap always preserves them.
		exactPerms := !(fsName == "osfs" && runtime.GOOS == "windows")
		for _, perm := range perms {
			t.Run(fmt.Sprintf("%s/%o", fsName, perm), func(t *testing.T) {
				fs, root := newFS(t)
				service, ds := newAtomicDataStorage(fs)
				key := filepath.Join(root, "nested", "result.bin")
				seedAtomicTarget(t, fs, key, "old content")
				require.NoError(t, fs.Chmod(key, perm))

				require.NoError(t, service.SaveData(context.Background(), ds, key, []byte("new content")))
				requireAtomicTarget(t, fs, key, "new content")
				info, err := fs.Stat(key)
				require.NoError(t, err)
				if exactPerms {
					require.Equal(t, perm, info.Mode().Perm())
				}
				requireNoAtomicTempFiles(t, fs)

				_, _, err = service.SaveDataFromReader(
					context.Background(),
					ds,
					key,
					strings.NewReader("streamed content"),
				)
				require.NoError(t, err)
				requireAtomicTarget(t, fs, key, "streamed content")
				info, err = fs.Stat(key)
				require.NoError(t, err)
				if exactPerms {
					require.Equal(t, perm, info.Mode().Perm())
				}
				requireNoAtomicTempFiles(t, fs)
			})
		}
	}
}

func TestDataStorageSaveDataAtomicFailuresPreserveTarget(t *testing.T) {
	writeErr := errors.New("injected write failure")
	closeErr := errors.New("injected close failure")
	renameErr := errors.New("injected rename failure")
	newContent := []byte("new content")

	tests := []struct {
		name    string
		newFS   func(afero.Fs) afero.Fs
		wantErr error
	}{
		{
			name: "write failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File: f,
						write: func(p []byte) (int, error) {
							n, err := f.Write(p[:len(p)/2])
							if err != nil {
								return n, err
							}

							return n, writeErr
						},
					}
				})
			},
			wantErr: writeErr,
		},
		{
			name: "short write",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File: f,
						write: func(p []byte) (int, error) {
							return len(p) - 1, nil
						},
					}
				})
			},
			wantErr: io.ErrShortWrite,
		},
		{
			name: "close failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File:     f,
						closeErr: closeErr,
					}
				})
			},
			wantErr: closeErr,
		},
		{
			name: "rename failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return &atomicTestFS{
					Fs: baseFS,
					rename: func(_, _ string) error {
						return renameErr
					},
				}
			},
			wantErr: renameErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseFS := afero.NewMemMapFs()
			key := "nested/result.bin"
			seedAtomicTarget(t, baseFS, key, "old content")

			service, ds := newAtomicDataStorage(tt.newFS(baseFS))
			err := service.SaveData(context.Background(), ds, key, newContent)
			require.ErrorIs(t, err, tt.wantErr)
			requireAtomicTarget(t, baseFS, key, "old content")
			requireNoAtomicTempFiles(t, baseFS)
		})
	}
}

func TestDataStorageSaveDataFromReaderAtomicFailuresPreserveTarget(t *testing.T) {
	readerErr := errors.New("injected reader failure")
	writeErr := errors.New("injected write failure")
	closeErr := errors.New("injected close failure")
	renameErr := errors.New("injected rename failure")

	tests := []struct {
		name    string
		newFS   func(afero.Fs) afero.Fs
		reader  func() io.Reader
		wantErr error
	}{
		{
			name: "reader failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return baseFS
			},
			reader: func() io.Reader {
				return &failingAtomicReader{
					data: []byte("partial"),
					err:  readerErr,
				}
			},
			wantErr: readerErr,
		},
		{
			name: "write failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File: f,
						write: func(p []byte) (int, error) {
							n, err := f.Write(p[:len(p)/2])
							if err != nil {
								return n, err
							}

							return n, writeErr
						},
					}
				})
			},
			reader: func() io.Reader {
				return strings.NewReader("new content")
			},
			wantErr: writeErr,
		},
		{
			name: "short write",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File: f,
						write: func(p []byte) (int, error) {
							return len(p) - 1, nil
						},
					}
				})
			},
			reader: func() io.Reader {
				return strings.NewReader("new content")
			},
			wantErr: io.ErrShortWrite,
		},
		{
			name: "close failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return wrapAtomicTempFile(baseFS, func(f afero.File) afero.File {
					return &atomicTestFile{
						File:     f,
						closeErr: closeErr,
					}
				})
			},
			reader: func() io.Reader {
				return strings.NewReader("new content")
			},
			wantErr: closeErr,
		},
		{
			name: "rename failure",
			newFS: func(baseFS afero.Fs) afero.Fs {
				return &atomicTestFS{
					Fs: baseFS,
					rename: func(_, _ string) error {
						return renameErr
					},
				}
			},
			reader: func() io.Reader {
				return strings.NewReader("new content")
			},
			wantErr: renameErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseFS := afero.NewMemMapFs()
			key := "nested/stream.bin"
			seedAtomicTarget(t, baseFS, key, "old content")

			service, ds := newAtomicDataStorage(tt.newFS(baseFS))
			savedKey, written, err := service.SaveDataFromReader(
				context.Background(),
				ds,
				key,
				tt.reader(),
			)
			require.ErrorIs(t, err, tt.wantErr)
			require.Empty(t, savedKey)
			require.Zero(t, written)
			requireAtomicTarget(t, baseFS, key, "old content")
			requireNoAtomicTempFiles(t, baseFS)
		})
	}
}
