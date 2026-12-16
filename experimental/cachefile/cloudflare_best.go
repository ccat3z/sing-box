package cachefile

import (
	"encoding/json"

	"github.com/sagernet/bbolt"
	"github.com/sagernet/sing-box/adapter"
)

// The cloudflare-best speed test's best IP lives in bucketCloudflareBest
// (cache.go), under one fixed key.

// LoadCloudflareBest returns the saved best IP of an outbound, nil if there is none.
func (c *CacheFile) LoadCloudflareBest(tag string) *adapter.CloudflareBestSelection {
	if tag == "" {
		return nil
	}
	var selection adapter.CloudflareBestSelection
	c.view(func(t *bbolt.Tx) error {
		bucket := c.bucket(t, bucketCloudflareBest)
		if bucket == nil {
			return nil
		}
		content := bucket.Get([]byte(tag))
		if len(content) == 0 {
			return nil
		}
		if json.Unmarshal(content, &selection) != nil {
			return nil
		}
		return nil
	})
	if !selection.Addr.IsValid() {
		return nil
	}
	selection.Addr = selection.Addr.Unmap()
	return &selection
}

func (c *CacheFile) StoreCloudflareBest(tag string, selection *adapter.CloudflareBestSelection) error {
	if tag == "" || selection == nil {
		return nil
	}
	content, err := json.Marshal(selection)
	if err != nil {
		return err
	}
	return c.batch(func(t *bbolt.Tx) error {
		bucket, err := c.createBucket(t, bucketCloudflareBest)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(tag), content)
	})
}

func (c *CacheFile) DeleteCloudflareBest(tag string) error {
	if tag == "" {
		return nil
	}
	return c.batch(func(t *bbolt.Tx) error {
		bucket := c.bucket(t, bucketCloudflareBest)
		if bucket == nil {
			return nil
		}
		return bucket.Delete([]byte(tag))
	})
}
