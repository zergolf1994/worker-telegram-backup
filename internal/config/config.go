package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	UploadSettings
	URLScraping            string
	Mode, Address, DataDir string
	PartSize               int64
	UploadDC               int
	UploadMediaOnly        bool
	DownloadThreads        int
	DownloadParallelParts  int
	DownloadMaxThreads     int
	APIID                  int
	APIHash                string
	Phone                  string
	Version                int64
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func channelID(key string) (int64, error) {
	v := env(key, "")
	id, err := strconv.ParseInt(v, 10, 64)
	// Bot API channel IDs use -(1e12 + MTProto ID).
	if id < -1000000000000 {
		id = -(id + 1000000000000)
	}
	if err != nil || id <= 0 || id >= 1000000000000 {
		return 0, fmt.Errorf("invalid %s, use the positive ID from login", key)
	}
	return id, nil
}

// Bootstrap only reads the settings needed to open the database and bind HTTP.
func Bootstrap() (Config, error) {
	var c Config
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	c.Mode = env("BACKUP_MODE", "telegram")
	if c.Mode != "local" && c.Mode != "telegram" {
		return c, errors.New("BACKUP_MODE must be local or telegram")
	}
	c.DataDir = env("DATA_DIR", "./data")
	port, err := strconv.Atoi(env("DASHBOARD_PORT", env("PORT", "8896")))
	if err != nil || port < 1 || port > 65535 {
		return c, errors.New("invalid DASHBOARD_PORT")
	}
	host := env("DASHBOARD_HOST", "127.0.0.1")
	if host != "127.0.0.1" && host != "0.0.0.0" {
		return c, errors.New("DASHBOARD_HOST must be 127.0.0.1 or 0.0.0.0")
	}
	c.Address = fmt.Sprintf("%s:%d", host, port)
	c.PartSize = 500000000
	c.UploadSettings = DefaultUploadSettings()
	c.DownloadThreads = 3
	c.DownloadParallelParts = 1
	c.DownloadMaxThreads = 9
	return c, nil
}

var phonePattern = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

func (c Config) PublicDashboard() bool { return strings.HasPrefix(c.Address, "0.0.0.0:") }

func (c Config) Ready() bool { return c.Mode == "local" || c.APIID != 0 && c.APIHash != "" }

func (c Config) Validate() error {
	if err := c.UploadSettings.Effective().ValidateUpload(); err != nil {
		return err
	}
	if c.UploadDC < 0 || c.UploadDC > 5 || (c.UploadMediaOnly && c.UploadDC != 4) {
		return errors.New("เลือก Auto, DC1–DC5 หรือ Media-only DC4")
	}
	if c.PartSize < 1000000 || c.PartSize > 1900<<20 || c.PartSize%1000000 != 0 && c.PartSize%(1<<20) != 0 {
		return errors.New("ขนาดส่วนต้องอยู่ระหว่าง 1 ถึง 1,900 MB")
	}
	if c.DownloadThreads < 1 || c.DownloadThreads > 4 {
		return errors.New("กำหนดจำนวนเธรดต่อส่วนระหว่าง 1 ถึง 4")
	}
	if c.DownloadParallelParts < 1 || c.DownloadParallelParts > 8 {
		return errors.New("กำหนดจำนวนส่วนที่โหลดพร้อมกันระหว่าง 1 ถึง 8")
	}
	if c.DownloadMaxThreads < 1 || c.DownloadMaxThreads > 32 {
		return errors.New("กำหนดเธรดสูงสุดระหว่าง 1 ถึง 32")
	}
	if c.Phone != "" && !phonePattern.MatchString(c.Phone) {
		return errors.New("กรอกเบอร์พร้อมรหัสประเทศ เช่น +66812345678")
	}
	if c.Mode == "local" && c.APIID == 0 && c.APIHash == "" {
		return nil
	}
	if c.APIID < 1 || c.APIID > 2147483647 {
		return errors.New("กรอก Telegram API ID ให้ถูกต้อง")
	}
	if _, err := hex.DecodeString(c.APIHash); err != nil || len(c.APIHash) != 32 {
		return errors.New("API Hash ต้องมี 32 ตัว ใช้เลข 0–9 และตัวอักษร a–f")
	}
	return nil
}

// Legacy reads the previous env format once, before the first SQLite save.
func Legacy(c Config) (Config, error) {
	key, value, unit := "PART_SIZE_MB", env("PART_SIZE_MB", ""), int64(1000000)
	if value == "" && env("PART_SIZE_MIB", "") != "" {
		key, value, unit = "PART_SIZE_MIB", env("PART_SIZE_MIB", ""), 1<<20
	}
	if value != "" {
		size, err := strconv.ParseInt(value, 10, 64)
		if err != nil || size < 1 || size > 1900 {
			return c, fmt.Errorf("%s must be 1..1900", key)
		}
		c.PartSize = size * unit
	}
	for key, field := range map[string]*int{"DOWNLOAD_THREADS": &c.DownloadThreads, "DOWNLOAD_PARALLEL_PARTS": &c.DownloadParallelParts, "DOWNLOAD_MAX_THREADS": &c.DownloadMaxThreads} {
		if v := env(key, ""); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return c, fmt.Errorf("invalid %s", key)
			}
			*field = n
		}
	}
	c.APIID, _ = strconv.Atoi(env("TELEGRAM_API_ID", ""))
	c.APIHash = env("TELEGRAM_API_HASH", "")
	c.Phone = env("TELEGRAM_PHONE", "")
	if c.APIID == 0 || c.APIHash == "" {
		c.APIID = 0
		c.APIHash = ""
		check := c
		check.Mode = "local"
		return c, check.Validate()
	}
	return c, c.Validate()
}

// LegacyChannels is used only before the first database import.
func LegacyChannels() (int64, int64, error) {
	if env("TELEGRAM_SOURCE_CHANNEL_ID", "") == "" {
		return 0, 0, nil
	}
	source, err := channelID("TELEGRAM_SOURCE_CHANNEL_ID")
	if err != nil {
		return 0, 0, err
	}
	processed := source
	if env("TELEGRAM_PROCESSED_CHANNEL_ID", "") != "" {
		processed, err = channelID("TELEGRAM_PROCESSED_CHANNEL_ID")
	}
	return source, processed, err
}
