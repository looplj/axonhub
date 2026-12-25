package biz

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/samber/lo"
	"github.com/spf13/afero"
	"github.com/spf13/afero/gcsfs"
	"github.com/studio-b12/gowebdav"
	"go.uber.org/fx"
	"golang.org/x/oauth2/google"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awscredentials "github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3fs "github.com/looplj/afero-s3"
	webdavfs "github.com/looplj/afero-webdav"
	googleoption "google.golang.org/api/option"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

// DataStorageService handles data storage operations.
type DataStorageService struct {
	*AbstractService

	SystemService *SystemService
	Cache         xcache.Cache[ent.DataStorage]

	// fsCache caches afero filesystem instances by data storage ID
	fsCache map[int]afero.Fs
	// objectStoreCache caches native object-store clients (S3) by data storage ID.
	// Guarded by fsCacheMu and invalidated in lockstep with fsCache.
	objectStoreCache map[int]ObjectStore
	fsCacheMu        sync.RWMutex
	latestUpdate     time.Time
}

// DataStorageServiceParams holds the dependencies for DataStorageService.
type DataStorageServiceParams struct {
	fx.In

	SystemService *SystemService
	CacheConfig   xcache.Config
	Client        *ent.Client
}

// NewDataStorageService creates a new DataStorageService.
func NewDataStorageService(params DataStorageServiceParams) *DataStorageService {
	svc := &DataStorageService{
		AbstractService: &AbstractService{
			db: params.Client,
		},
		SystemService:    params.SystemService,
		Cache:            xcache.NewFromConfig[ent.DataStorage](params.CacheConfig),
		fsCache:          make(map[int]afero.Fs),
		objectStoreCache: make(map[int]ObjectStore),
	}
	svc.reloadFileSystemsPeriodically(context.Background())

	return svc
}

func (s *DataStorageService) RegisterScheduledTasks(ctx context.Context, sched *scheduler.Scheduler) error {
	return sched.Register(ctx, scheduler.TaskSpec{
		Name:        "datastorage-fs-reload",
		Description: "Refresh data storage filesystem cache every minute",
		CronExpr:    "*/1 * * * *",
		Timezone:    "UTC",
	}, s.reloadFileSystemsPeriodically)
}

func (s *DataStorageService) refreshFileSystems(ctx context.Context) error {
	latestUpdatedStorage, err := s.entFromContext(ctx).DataStorage.Query().
		Order(ent.Desc(datastorage.FieldUpdatedAt)).
		First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}

	if latestUpdatedStorage != nil {
		if !latestUpdatedStorage.UpdatedAt.After(s.latestUpdate) {
			log.Debug(ctx, "no data storage updates detected")
			return nil
		}

		s.latestUpdate = latestUpdatedStorage.UpdatedAt
	} else {
		s.latestUpdate = time.Time{}
	}

	storages, err := s.entFromContext(ctx).DataStorage.Query().
		Where(datastorage.StatusEQ(datastorage.StatusActive)).
		All(ctx)
	if err != nil {
		return err
	}

	newCache := make(map[int]afero.Fs, len(storages))

	for _, ds := range storages {
		if ds.Type == datastorage.TypeDatabase {
			continue
		}

		fs, err := s.buildFileSystem(ctx, ds)
		if err != nil {
			log.Warn(ctx, "failed to build data storage filesystem",
				log.Int("data_storage_id", ds.ID),
				log.String("data_storage_name", ds.Name),
				log.String("type", ds.Type.String()),
				log.Cause(err),
			)

			continue
		}

		newCache[ds.ID] = fs
	}

	s.fsCacheMu.Lock()
	s.fsCache = newCache
	// Drop cached native object-store clients so changed configs are rebuilt lazily.
	s.objectStoreCache = make(map[int]ObjectStore)
	s.fsCacheMu.Unlock()

	log.Info(ctx, "refreshed data storage filesystems", log.Int("count", len(newCache)))

	return nil
}

func (s *DataStorageService) buildFileSystem(ctx context.Context, ds *ent.DataStorage) (afero.Fs, error) {
	switch ds.Type {
	case datastorage.TypeDatabase:
		return nil, fmt.Errorf("database storage does not support file system operations")
	case datastorage.TypeFs:
		if ds.Settings == nil || ds.Settings.Directory == nil {
			return nil, fmt.Errorf("directory not configured for fs storage")
		}

		return afero.NewBasePathFs(afero.NewOsFs(), *ds.Settings.Directory), nil
	case datastorage.TypeS3:
		if ds.Settings == nil || ds.Settings.S3 == nil {
			return nil, fmt.Errorf("s3 settings not configured")
		}

		fs, err := s.createS3Fs(ctx, ds.Settings.S3)
		if err != nil {
			return nil, fmt.Errorf("failed to create s3 filesystem: %w", err)
		}

		return fs, nil
	case datastorage.TypeGcs:
		if ds.Settings == nil || ds.Settings.GCS == nil {
			return nil, fmt.Errorf("gcs settings not configured")
		}

		fs, err := s.createGcsFs(ctx, ds.Settings.GCS)
		if err != nil {
			return nil, fmt.Errorf("failed to create gcs filesystem: %w", err)
		}

		return fs, nil
	case datastorage.TypeWebdav:
		if ds.Settings == nil || ds.Settings.WebDAV == nil {
			return nil, fmt.Errorf("webdav settings not configured")
		}

		fs, err := s.createWebDAVFs(ctx, ds, ds.Settings.WebDAV)
		if err != nil {
			return nil, fmt.Errorf("failed to create webdav filesystem: %w", err)
		}

		return fs, nil
	default:
		return nil, fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

// CreateDataStorage creates a new data storage record and refreshes relevant caches.
func (s *DataStorageService) CreateDataStorage(ctx context.Context, input *ent.CreateDataStorageInput) (*ent.DataStorage, error) {
	// Check for duplicate data storage name
	exists, err := ent.FromContext(ctx).DataStorage.Query().
		Where(datastorage.Name(input.Name)).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to check data storage name uniqueness: %w", err)
	}

	if exists {
		return nil, xerrors.DuplicateNameError("data storage", input.Name)
	}

	dataStorage, err := ent.FromContext(ctx).DataStorage.Create().
		SetName(input.Name).
		SetSettings(input.Settings).
		SetDescription(input.Description).
		SetType(input.Type).
		SetPrimary(false).
		SetStatus(datastorage.StatusActive).Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create data storage: %w", err)
	}

	// Clear caches so subsequent reads observe the latest data.
	_ = s.InvalidateAllDataStorageCache(ctx)
	_ = s.InvalidateFsCache(dataStorage.ID)

	return dataStorage, nil
}

// UpdateDataStorage updates an existing data storage record and refreshes relevant caches.
func (s *DataStorageService) UpdateDataStorage(ctx context.Context, id int, input *ent.UpdateDataStorageInput) (*ent.DataStorage, error) {
	// First, get the existing data storage to access current settings
	existing, err := ent.FromContext(ctx).DataStorage.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get data storage: %w", err)
	}

	// Check for duplicate name if being updated
	if input.Name != nil && *input.Name != existing.Name {
		exists, err := ent.FromContext(ctx).DataStorage.Query().
			Where(
				datastorage.Name(*input.Name),
				datastorage.IDNEQ(id),
			).
			Exist(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to check data storage name uniqueness: %w", err)
		}

		if exists {
			return nil, xerrors.DuplicateNameError("data storage", *input.Name)
		}
	}

	// Build updated settings by merging with existing settings
	// Sensitive fields (credentials) are only updated if explicitly provided
	var updatedSettings *objects.DataStorageSettings
	if input.Settings != nil {
		updatedSettings = s.mergeSettings(existing.Settings, input.Settings)
	}

	mutation := ent.FromContext(ctx).DataStorage.
		UpdateOneID(id).
		SetNillableName(input.Name).
		SetNillableDescription(input.Description).
		SetNillableStatus(input.Status)

	if input.Settings != nil {
		mutation.SetSettings(updatedSettings)
	}

	dataStorage, err := mutation.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update data storage: %w", err)
	}

	_ = s.InvalidateDataStorageCache(ctx, dataStorage.ID)

	_ = s.InvalidateFsCache(dataStorage.ID)
	if dataStorage.Primary {
		_ = s.InvalidatePrimaryDataStorageCache(ctx)
	}

	return dataStorage, nil
}

// GetDataStorageByID returns a data storage by ID with caching support.
func (s *DataStorageService) GetDataStorageByID(ctx context.Context, id int) (*ent.DataStorage, error) {
	cacheKey := fmt.Sprintf("datastorage:%d", id)

	// Try to get from cache first
	if cached, err := s.Cache.Get(ctx, cacheKey); err == nil {
		return &cached, nil
	}

	ds, err := ent.FromContext(ctx).DataStorage.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to get data storage by ID %d: %w", id, err)
	}

	// Cache the result for 30 minutes
	if err := s.Cache.Set(ctx, cacheKey, *ds, xcache.WithExpiration(30*time.Minute)); err != nil {
		// Log cache error but don't fail the request
		// Could add logging here if needed
	}

	return ds, nil
}

// GetPrimaryDataStorage returns the primary data storage.
func (s *DataStorageService) GetPrimaryDataStorage(ctx context.Context) (*ent.DataStorage, error) {
	cacheKey := "datastorage:primary"

	// Try to get from cache first
	if cached, err := s.Cache.Get(ctx, cacheKey); err == nil {
		return &cached, nil
	}

	ds, err := ent.FromContext(ctx).DataStorage.Query().
		Where(datastorage.Primary(true)).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get primary data storage: %w", err)
	}

	// Cache the result for 30 minutes
	if err := s.Cache.Set(ctx, cacheKey, *ds, xcache.WithExpiration(30*time.Minute)); err != nil {
		// Log cache error but don't fail the request
	}

	return ds, nil
}

// GetDefaultDataStorage returns the default data storage configured in system settings.
// If no default is configured, it returns the primary data storage.
func (s *DataStorageService) GetDefaultDataStorage(ctx context.Context) (*ent.DataStorage, error) {
	// Try to get default data storage ID from system settings
	defaultID, err := s.SystemService.DefaultDataStorageID(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			// No default configured, use primary
			return s.GetPrimaryDataStorage(ctx)
		}

		return nil, fmt.Errorf("failed to get default data storage ID: %w", err)
	}

	// Get the data storage by ID using cached method
	ds, err := s.GetDataStorageByID(ctx, defaultID)
	if err != nil {
		if ent.IsNotFound(err) {
			// Configured storage not found, fall back to primary
			return s.GetPrimaryDataStorage(ctx)
		}

		return nil, fmt.Errorf("failed to get data storage: %w", err)
	}

	return ds, nil
}

// InvalidateDataStorageCache invalidates the cache for a specific data storage.
func (s *DataStorageService) InvalidateDataStorageCache(ctx context.Context, id int) error {
	cacheKey := fmt.Sprintf("datastorage:%d", id)
	return s.Cache.Delete(ctx, cacheKey)
}

// InvalidatePrimaryDataStorageCache invalidates the primary data storage cache.
func (s *DataStorageService) InvalidatePrimaryDataStorageCache(ctx context.Context) error {
	return s.Cache.Delete(ctx, "datastorage:primary")
}

// InvalidateAllDataStorageCache clears all data storage related cache entries.
func (s *DataStorageService) InvalidateAllDataStorageCache(ctx context.Context) error {
	// Also clear filesystem cache
	s.fsCacheMu.Lock()
	s.fsCache = make(map[int]afero.Fs)
	s.objectStoreCache = make(map[int]ObjectStore)
	s.fsCacheMu.Unlock()

	s.latestUpdate = time.Time{}

	return s.Cache.Clear(ctx)
}

// InvalidateFsCache invalidates the cached filesystem for a specific data storage.
func (s *DataStorageService) InvalidateFsCache(id int) error {
	s.fsCacheMu.Lock()
	delete(s.fsCache, id)
	delete(s.objectStoreCache, id)
	s.fsCacheMu.Unlock()

	return nil
}

// newS3Client builds an aws-sdk-go-v2 S3 client from the given config. It uses
// an adaptive retryer (client-side rate limiting + backoff/jitter) so throttling
// (HTTP 503 SlowDown) does not trigger a retry storm that multiplies Class A
// operations under load. The client is shared by createS3Fs (the afero adapter
// used by GetFileSystem) and the native s3ObjectStore (byte Save/Load/Delete).
func newS3Client(ctx context.Context, s3Config *objects.S3) (*awss3.Client, error) {
	return newS3ClientWithHTTPClient(ctx, s3Config, nil)
}

// newS3ClientWithHTTPClient is newS3Client with an optional custom HTTP client.
// Production passes nil so the SDK builds its own client; tests inject the
// httptest TLS server's client to exercise the real request-signing path.
func newS3ClientWithHTTPClient(ctx context.Context, s3Config *objects.S3, httpClient aws.HTTPClient) (*awss3.Client, error) {
	credProvider := awscredentials.NewStaticCredentialsProvider(
		s3Config.AccessKey,
		s3Config.SecretKey,
		"",
	)

	loadOptions := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(s3Config.Region),
		awsconfig.WithCredentialsProvider(credProvider),
		// Disable the SDK's default trailing (streaming) checksums. Since
		// aws-sdk-go-v2 v1.26 the default is RequestChecksumCalculationWhenSupported,
		// which makes PutObject compute a CRC32 and, over HTTPS, send it as an
		// aws-chunked trailer (Content-Encoding: aws-chunked, x-amz-trailer, and
		// x-amz-content-sha256: STREAMING-UNSIGNED-PAYLOAD-TRAILER). Aliyun OSS's
		// S3-compatible API does not implement aws-chunked trailers: it accepted
		// the upload with HTTP 200 but stored a 0-byte object, while Cloudflare R2
		// (which does support the trailer) worked. WhenRequired keeps checksums
		// available for callers that explicitly ask for one (e.g.
		// ChecksumAlgorithm on the input) while sending a plain signed payload by
		// default, which every S3-compatible store accepts.
		awsconfig.WithRequestChecksumCalculation(aws.RequestChecksumCalculationWhenRequired),
		// Likewise only validate response checksums when the operation requires
		// it, so stores that omit x-amz-checksum-* headers are not rejected.
		awsconfig.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired),
		awsconfig.WithRetryer(func() aws.Retryer {
			return retry.AddWithMaxAttempts(retry.NewAdaptiveMode(), 3)
		}),
	}
	if httpClient != nil {
		loadOptions = append(loadOptions, awsconfig.WithHTTPClient(httpClient))
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	return awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		if s3Config.Endpoint != "" {
			o.BaseEndpoint = lo.ToPtr(s3Config.Endpoint)
		}
		// Enable Path Style access for S3 compatible storage services (e.g., MinIO, Ceph RGW)
		o.UsePathStyle = s3Config.PathStyle
	}), nil
}

// createS3Fs creates an S3 filesystem using the afero-s3 adapter.
func (s *DataStorageService) createS3Fs(ctx context.Context, s3Config *objects.S3) (afero.Fs, error) {
	client, err := newS3Client(ctx, s3Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create s3 client: %w", err)
	}

	// NOTE: do NOT wrap baseFs in afero.NewCacheOnReadFs(..., afero.NewMemMapFs(), ...).
	// That in-memory layer is never evicted (afero's cacheTime only re-checks
	// freshness on read), so it retained a copy of every request/response body
	// ever written and caused recurring OOMs. Request/response bodies are
	// write-once and read rarely (admin request-detail view), so reads go
	// directly to the object store instead of through an in-memory cache.
	return s3fs.NewFsFromClient(s3Config.BucketName, client), nil
}

// createGcsFs creates a GCS filesystem using the afero gcsfs adapter.
func (s *DataStorageService) createGcsFs(ctx context.Context, gcsConfig *objects.GCS) (afero.Fs, error) {
	// Parse GCP credentials
	creds, err := google.CredentialsFromJSON(ctx, []byte(gcsConfig.Credential), storage.ScopeFullControl)
	if err != nil {
		return nil, fmt.Errorf("failed to parse GCP credentials: %w", err)
	}

	// Create GCS client
	client, err := storage.NewClient(context.Background(), googleoption.WithCredentials(creds))
	if err != nil {
		return nil, fmt.Errorf("failed to create GCS client: %w", err)
	}

	// Create GCS filesystem
	fs, err := gcsfs.NewGcsFSFromClient(context.Background(), client)
	if err != nil {
		return nil, fmt.Errorf("failed to create GCS filesystem: %w", err)
	}

	// NOTE: do NOT wrap in afero.NewCacheOnReadFs(..., afero.NewMemMapFs(), ...).
	// The in-memory layer is never evicted and leaks every body forever (see
	// createS3Fs). Reads go directly to the object store.
	return afero.NewBasePathFs(fs, gcsConfig.BucketName), nil
}

// createWebDAVFs creates a WebDAV filesystem using the afero-webdav adapter.
func (s *DataStorageService) createWebDAVFs(_ context.Context, ds *ent.DataStorage, cfg *objects.WebDAV) (afero.Fs, error) {
	client := gowebdav.NewClient(cfg.URL, cfg.Username, cfg.Password)
	client.SetTimeout(time.Minute * 10)
	if cfg.InsecureSkipTLS {
		//nolint:gosec // InsecureSkipVerify is configurable by the user.
		client.SetTransport(&http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		})
	}

	fs := webdavfs.NewFsFromClient(client)

	path := ""
	if cfg.Path != "" {
		path = cfg.Path
	} else if ds.Settings.Directory != nil {
		path = *ds.Settings.Directory
	}

	// Normalize WebDAV path for Synology/NAS compatibility:
	// BasePathFs and the underlying webdav client may concatenate paths such that it results in "/path/to/file",
	// which some WEBDAV servers reject with 405. By trimming the leading slash from the base path,
	// we ensure the final path sent is relative/normalized according to server expectations.
	path = strings.TrimPrefix(path, "/")

	if path != "" {
		return afero.NewBasePathFs(fs, path), nil
	}

	return fs, nil
}

// GetFileSystem returns an afero.Fs for the given data storage.
// Filesystem instances are cached to avoid recreating them on every call.
func (s *DataStorageService) GetFileSystem(ctx context.Context, ds *ent.DataStorage) (afero.Fs, error) {
	// Check cache first
	s.fsCacheMu.RLock()

	if fs, ok := s.fsCache[ds.ID]; ok {
		s.fsCacheMu.RUnlock()
		return fs, nil
	}

	s.fsCacheMu.RUnlock()

	fs, err := s.buildFileSystem(ctx, ds)
	if err != nil {
		return nil, err
	}

	// Cache the filesystem instance
	s.fsCacheMu.Lock()
	s.fsCache[ds.ID] = fs
	s.fsCacheMu.Unlock()

	return fs, nil
}

// SaveData saves data to the specified data storage.
func (s *DataStorageService) SaveData(ctx context.Context, ds *ent.DataStorage, key string, data []byte) error {
	switch ds.Type {
	case datastorage.TypeDatabase:
		return nil
	case datastorage.TypeFs, datastorage.TypeS3, datastorage.TypeGcs, datastorage.TypeWebdav:
		// Object-store backends (S3) write in a single PutObject via a native
		// client; other backends fall back to the afero filesystem path below.
		if store, ok, err := s.objectStoreFor(ctx, ds); err != nil {
			return err
		} else if ok {
			return store.PutObject(ctx, normalizeObjectKey(key), data)
		}

		// For file-based storage, write to file system
		fs, err := s.GetFileSystem(ctx, ds)
		if err != nil {
			return fmt.Errorf("failed to get file system: %w", err)
		}

		if ds.Type == datastorage.TypeFs {
			key = filepath.FromSlash(key)
			err = fs.MkdirAll(filepath.Dir(key), 0o777)
			if err != nil {
				return fmt.Errorf("failed to create directory: %w, key: %s", err, key)
			}

			if err := writeFileAtomic(fs, key, data); err != nil {
				return fmt.Errorf("failed to write file: %w, key: %s", err, key)
			}

			return nil
		} else if ds.Type == datastorage.TypeWebdav {
			// For WebDAV, remove leading slash to avoid 405 error on some servers (e.g., Synology)
			key = strings.TrimPrefix(key, "/")

			err = s.mkdirAll(fs, filepath.Dir(key))
			if err != nil {
				return fmt.Errorf("failed to create directory: %w, key: %s", err, key)
			}
		}

		// For S3 with PathStyle enabled, remove leading slash from key
		// to avoid InvalidArgument error from S3 compatible storage services
		if isS3PathStyle(ds) {
			key = strings.TrimPrefix(key, "/")
		}

		// Write data to file. afero.WriteFile creates the object in a single
		// write. We deliberately do NOT pre-create it with fs.Create()+Close():
		// on object stores (afero-s3) that issued two extra empty PutObject
		// (Class A) calls per save with no benefit.
		if err := afero.WriteFile(fs, key, data, 0o777); err != nil {
			return fmt.Errorf("failed to write file: %w, key: %s", err, key)
		}

		return nil
	default:
		return fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

// SaveDataFromReader streams data from a reader to the specified data storage.
// It returns the storage key and the number of bytes written.
// Database storage is not supported because it requires the full data as a string.
func (s *DataStorageService) SaveDataFromReader(ctx context.Context, ds *ent.DataStorage, key string, r io.Reader) (string, int64, error) {
	switch ds.Type {
	case datastorage.TypeDatabase:
		return "", 0, fmt.Errorf("database storage does not support streaming writes")
	case datastorage.TypeFs, datastorage.TypeS3, datastorage.TypeGcs, datastorage.TypeWebdav:
		// Object-store backends (S3) stream via a native uploader with a tuned
		// part size; other backends fall back to the afero filesystem path below.
		if store, ok, err := s.objectStoreFor(ctx, ds); err != nil {
			return "", 0, err
		} else if ok {
			nk := normalizeObjectKey(key)

			n, err := store.PutObjectStream(ctx, nk, r, -1)
			if err != nil {
				return "", 0, err
			}

			return nk, n, nil
		}

		fs, err := s.GetFileSystem(ctx, ds)
		if err != nil {
			return "", 0, fmt.Errorf("failed to get file system: %w", err)
		}

		if ds.Type == datastorage.TypeFs {
			key = filepath.FromSlash(key)
			if err := fs.MkdirAll(filepath.Dir(key), 0o777); err != nil {
				return "", 0, fmt.Errorf("failed to create directory: %w, key: %s", err, key)
			}

			n, err := writeReaderAtomic(fs, key, r)
			if err != nil {
				return "", 0, fmt.Errorf("failed to write file: %w, key: %s", err, key)
			}

			return key, n, nil
		} else if ds.Type == datastorage.TypeWebdav {
			// For WebDAV, remove leading slash to avoid 405 error on some servers (e.g., Synology)
			key = strings.TrimPrefix(key, "/")
			if err := s.mkdirAll(fs, filepath.Dir(key)); err != nil {
				return "", 0, fmt.Errorf("failed to create directory: %w, key: %s", err, key)
			}
		} else if isS3PathStyle(ds) {
			key = strings.TrimPrefix(key, "/")
		}

		// Open for writing without pre-creating the object. On object stores,
		// fs.Create() issues a redundant empty PutObject (Class A) before the
		// real upload; OpenFile only sets up the write stream.
		f, err := fs.OpenFile(key, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o777)
		if err != nil {
			return "", 0, fmt.Errorf("failed to create file: %w, key: %s", err, key)
		}
		defer f.Close()

		n, err := io.Copy(f, r)
		if err != nil {
			return "", 0, fmt.Errorf("failed to write file: %w, key: %s", err, key)
		}

		return key, n, nil
	default:
		return "", 0, fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

const atomicWriteTempPrefix = ".tmp-"

func writeFileAtomic(fs afero.Fs, key string, data []byte) error {
	_, err := writeAtomic(fs, key, func(f afero.File) (int64, error) {
		n, err := f.Write(data)
		if err == nil && n != len(data) {
			return int64(n), io.ErrShortWrite
		}

		return int64(n), err
	})

	return err
}

func writeReaderAtomic(fs afero.Fs, key string, r io.Reader) (int64, error) {
	return writeAtomic(fs, key, func(f afero.File) (int64, error) {
		return io.Copy(f, r)
	})
}

func writeAtomic(fs afero.Fs, key string, write func(afero.File) (int64, error)) (int64, error) {
	tempKey, f, err := createAtomicTempFile(fs, key)
	if err != nil {
		return 0, fmt.Errorf("failed to create temporary file: %w", err)
	}

	removeTemp := true
	defer func() {
		if removeTemp {
			_ = fs.Remove(tempKey)
		}
	}()

	written, writeErr := write(f)
	closeErr := f.Close()
	if writeErr != nil {
		if closeErr != nil {
			writeErr = errors.Join(writeErr, closeErr)
		}

		return 0, fmt.Errorf("failed to write temporary file: %w", writeErr)
	}

	if closeErr != nil {
		return 0, fmt.Errorf("failed to close temporary file: %w", closeErr)
	}

	if err := fs.Rename(tempKey, key); err != nil {
		return 0, fmt.Errorf("failed to rename temporary file: %w", err)
	}

	removeTemp = false

	return written, nil
}

func createAtomicTempFile(fs afero.Fs, key string) (string, afero.File, error) {
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", nil, err
	}

	perm := os.FileMode(0o777)
	preservePerm := false
	if info, err := fs.Stat(key); err == nil {
		perm = info.Mode().Perm()
		preservePerm = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", nil, err
	}

	tempKey := filepath.Join(
		filepath.Dir(key),
		fmt.Sprintf("%s%x", atomicWriteTempPrefix, suffix),
	)

	f, err := fs.OpenFile(tempKey, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return tempKey, nil, err
	}

	if preservePerm {
		if err := fs.Chmod(tempKey, perm); err != nil {
			_ = f.Close()
			_ = fs.Remove(tempKey)
			return "", nil, err
		}
	}

	return tempKey, f, nil
}

// DeleteData removes data stored under the provided key for the given data storage.
// It is a no-op for database storage because the data is kept in the database itself.
func (s *DataStorageService) DeleteData(ctx context.Context, ds *ent.DataStorage, key string) error {
	log.Debug(ctx, "Deleting data", log.String("key", key))

	switch ds.Type {
	case datastorage.TypeDatabase:
		return nil
	case datastorage.TypeFs, datastorage.TypeS3, datastorage.TypeGcs, datastorage.TypeWebdav:
		// Object-store backends (S3) delete with a single idempotent DeleteObject
		// (no pre-Stat / ListObjectsV2); other backends fall back to afero below.
		if store, ok, err := s.objectStoreFor(ctx, ds); err != nil {
			return err
		} else if ok {
			return store.DeleteObject(ctx, normalizeObjectKey(key))
		}

		fs, err := s.GetFileSystem(ctx, ds)
		if err != nil {
			return fmt.Errorf("failed to get file system: %w", err)
		}

		if ds.Type == datastorage.TypeFs {
			key = filepath.FromSlash(key)
		} else if isS3PathStyle(ds) {
			// For S3 with PathStyle enabled, remove leading slash from key
			// to avoid InvalidArgument error from S3 compatible storage services
			key = strings.TrimPrefix(key, "/")
		}

		if err := fs.Remove(key); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("failed to remove file: %w, key: %s", err, key)
		}

		return nil
	default:
		return fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

// LoadData loads data from the specified data storage.
// For database storage, it expects the data to be passed directly.
// For file system storage, it reads the data from the file.
func (s *DataStorageService) LoadData(ctx context.Context, ds *ent.DataStorage, key string) ([]byte, error) {
	switch ds.Type {
	case datastorage.TypeDatabase:
		// For database storage, the key is the data itself
		return []byte(key), nil
	case datastorage.TypeFs, datastorage.TypeS3, datastorage.TypeGcs, datastorage.TypeWebdav:
		// Object-store backends (S3) read with a single GetObject; a missing key
		// returns os.ErrNotExist (no ListObjectsV2). Others fall back to afero.
		if store, ok, err := s.objectStoreFor(ctx, ds); err != nil {
			return nil, err
		} else if ok {
			return store.GetObject(ctx, normalizeObjectKey(key))
		}

		// For file-based storage, read from file system
		fs, err := s.GetFileSystem(ctx, ds)
		if err != nil {
			return nil, fmt.Errorf("failed to get file system: %w", err)
		}

		if ds.Type == datastorage.TypeFs {
			key = filepath.FromSlash(key)
		} else if isS3PathStyle(ds) {
			// For S3 with PathStyle enabled, remove leading slash from key
			// to avoid InvalidArgument error from S3 compatible storage services
			key = strings.TrimPrefix(key, "/")
		}

		data, err := afero.ReadFile(fs, key)
		if err != nil {
			return nil, fmt.Errorf("failed to read file: %w", err)
		}

		return data, nil
	default:
		return nil, fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

// StatData returns the stored object size without loading its contents.
func (s *DataStorageService) StatData(ctx context.Context, ds *ent.DataStorage, key string) (int64, error) {
	if ds == nil {
		return 0, errors.New("data storage is nil")
	}

	switch ds.Type {
	case datastorage.TypeDatabase:
		return 0, errors.New("database storage does not support stat")
	case datastorage.TypeFs, datastorage.TypeS3, datastorage.TypeGcs, datastorage.TypeWebdav:
		if store, ok, err := s.objectStoreFor(ctx, ds); err != nil {
			return 0, err
		} else if ok {
			return store.StatObject(ctx, normalizeObjectKey(key))
		}

		fs, err := s.GetFileSystem(ctx, ds)
		if err != nil {
			return 0, fmt.Errorf("failed to get file system: %w", err)
		}

		if ds.Type == datastorage.TypeFs {
			key = filepath.FromSlash(key)
		} else if isS3PathStyle(ds) {
			key = strings.TrimPrefix(key, "/")
		}

		info, err := fs.Stat(key)
		if err != nil {
			return 0, fmt.Errorf("failed to stat file: %w", err)
		}

		return info.Size(), nil
	default:
		return 0, fmt.Errorf("unsupported storage type: %s", ds.Type)
	}
}

// isS3Provided checks if any S3 field is provided in the input (non-empty).
func isS3Provided(s3 *objects.S3) bool {
	if s3 == nil {
		return false
	}

	return s3.BucketName != "" || s3.Endpoint != "" || s3.Region != "" ||
		s3.AccessKey != "" || s3.SecretKey != ""
}

// isS3PathStyle checks if the data storage is S3 with PathStyle enabled.
// When PathStyle is enabled, the S3 client uses path-style addressing
// (e.g., https://s3.amazonaws.com/bucket-name/key) instead of virtual-hosted style
// (e.g., https://bucket-name.s3.amazonaws.com/key).
// PathStyle is required for S3-compatible storage services like MinIO or Ceph RGW.
func isS3PathStyle(ds *ent.DataStorage) bool {
	return ds.Type == datastorage.TypeS3 && ds.Settings != nil && ds.Settings.S3 != nil && ds.Settings.S3.PathStyle
}

// isGCSProvided checks if any GCS field is provided in the input (non-empty).
func isGCSProvided(gcs *objects.GCS) bool {
	if gcs == nil {
		return false
	}

	return gcs.BucketName != "" || gcs.Credential != ""
}

// mergeSettings merges existing and new settings, preserving sensitive fields
// that are empty in the new settings. This allows partial updates without
// accidentally clearing credentials.
func (s *DataStorageService) mergeSettings(existing, input *objects.DataStorageSettings) *objects.DataStorageSettings {
	// Start with the input settings as the base
	merged := &objects.DataStorageSettings{}

	// If no input, return existing
	if input == nil {
		return existing
	}

	// Merge Directory (non-sensitive)
	if input.Directory != nil {
		merged.Directory = input.Directory
	} else if existing != nil && existing.Directory != nil {
		merged.Directory = existing.Directory
	}

	// Merge DSN (sensitive for database)
	if input.DSN != nil {
		merged.DSN = input.DSN
	} else if existing != nil && existing.DSN != nil {
		merged.DSN = existing.DSN
	}

	// Merge S3 settings
	if isS3Provided(input.S3) {
		// Input S3 is provided, merge fields
		merged.S3 = &objects.S3{
			BucketName: input.S3.BucketName,
			Endpoint:   input.S3.Endpoint,
			Region:     input.S3.Region,
			PathStyle:  input.S3.PathStyle,
		}

		// Only update sensitive fields if they are non-empty
		if input.S3.AccessKey != "" {
			merged.S3.AccessKey = input.S3.AccessKey
		} else if existing.S3 != nil {
			merged.S3.AccessKey = existing.S3.AccessKey
		}

		if input.S3.SecretKey != "" {
			merged.S3.SecretKey = input.S3.SecretKey
		} else if existing.S3 != nil {
			merged.S3.SecretKey = existing.S3.SecretKey
		}
	} else if existing.S3 != nil {
		// No S3 input provided, preserve existing S3 config
		merged.S3 = &objects.S3{}
		*merged.S3 = *existing.S3
	}

	// Merge GCS settings
	if isGCSProvided(input.GCS) {
		// Input GCS is provided, merge fields
		merged.GCS = &objects.GCS{
			BucketName: input.GCS.BucketName,
		}

		// Only update sensitive field if it is non-empty
		if input.GCS.Credential != "" {
			merged.GCS.Credential = input.GCS.Credential
		} else if existing.GCS != nil {
			merged.GCS.Credential = existing.GCS.Credential
		}
	} else if existing.GCS != nil {
		// No GCS input provided, preserve existing GCS config
		merged.GCS = &objects.GCS{}
		*merged.GCS = *existing.GCS
	}

	// Merge WebDAV settings
	if isWebDAVProvided(input.WebDAV) {
		// Input WebDAV is provided, merge fields
		merged.WebDAV = &objects.WebDAV{
			URL:             input.WebDAV.URL,
			Username:        input.WebDAV.Username,
			InsecureSkipTLS: input.WebDAV.InsecureSkipTLS,
			Path:            input.WebDAV.Path,
		}

		// Only update sensitive field if it is non-empty
		if input.WebDAV.Password != "" {
			merged.WebDAV.Password = input.WebDAV.Password
		} else if existing.WebDAV != nil {
			merged.WebDAV.Password = existing.WebDAV.Password
		}
	} else if existing.WebDAV != nil {
		// No WebDAV input provided, preserve existing WebDAV config
		merged.WebDAV = &objects.WebDAV{}
		*merged.WebDAV = *existing.WebDAV
	}

	return merged
}

// isWebDAVProvided checks if any WebDAV field is provided in the input (non-empty).
func isWebDAVProvided(webdav *objects.WebDAV) bool {
	if webdav == nil {
		return false
	}

	return webdav.URL != "" || webdav.Username != "" || webdav.Password != "" || webdav.Path != ""
}

func (s *DataStorageService) mkdirAll(fs afero.Fs, dir string) error {
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}

	// Normalize path separators to / for consistent splitting
	dir = filepath.ToSlash(dir)
	dir = strings.Trim(dir, "/")
	parts := strings.Split(dir, "/")

	var current string
	for _, part := range parts {
		if current == "" {
			current = part
		} else {
			current = current + "/" + part
		}

		err := fs.Mkdir(current, 0o777)
		if err != nil {
			// Ignore "already exists" errors. WebDAV servers might return 405 or 409
			// if the directory already exists. We check existence only as a fallback.
			//nolint:staticcheck // bypass SA4006 false positive on older staticcheck versions
			isDir, errDir := afero.DirExists(fs, current)
			if errDir == nil && isDir {
				continue
			}
			// If Mkdir failed and we can't confirm it exists, we might still want to continue
			// as some WebDAV implementations are quirky.
		}
	}

	return nil
}
