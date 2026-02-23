package main

import (
	"encoding/json"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"

	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// Config structure for application settings
type Config struct {
	LatenessThreshold string `json:"lateness_threshold"` // HH:MM format
}

var (
	config     Config
	configMux  sync.RWMutex
	configPath = "config.json"
)

// Load config from file
func loadConfig() error {
	configMux.Lock()
	defer configMux.Unlock()

	// Check if config file exists
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		// Create default config
		config = Config{
			LatenessThreshold: "07:00",
		}
		return saveConfigUnsafe()
	}

	// Read config file
	data, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}

	// Parse JSON
	if err := json.Unmarshal(data, &config); err != nil {
		return err
	}

	log.Printf("Config loaded: lateness_threshold=%s", config.LatenessThreshold)
	return nil
}

// Save config to file (must be called with lock held)
func saveConfigUnsafe() error {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}

	if err := os.WriteFile(configPath, data, 0644); err != nil {
		return err
	}

	log.Printf("Config saved: lateness_threshold=%s", config.LatenessThreshold)
	return nil
}

// Get lateness threshold with read lock
func getLatenessThreshold() string {
	configMux.RLock()
	defer configMux.RUnlock()
	return config.LatenessThreshold
}

// Set lateness threshold with write lock
func setLatenessThreshold(threshold string) error {
	configMux.Lock()
	defer configMux.Unlock()
	config.LatenessThreshold = threshold
	return saveConfigUnsafe()
}

func main() {
	app := pocketbase.New()

	// Load configuration file
	if err := loadConfig(); err != nil {
		log.Printf("Warning: Failed to load config, using defaults: %v", err)
	}

	// Filter NIS field from siswa collection for non-superusers
	app.OnRecordEnrich("siswa").BindFunc(func(e *core.RecordEnrichEvent) error {
		// Check if the requester is a superuser/admin
		isSuperuser := e.RequestInfo != nil && e.RequestInfo.Auth != nil && e.RequestInfo.Auth.Collection().Name == "_superusers"
		isAdmin := e.RequestInfo != nil && e.RequestInfo.Auth != nil && e.RequestInfo.Auth.Collection().Name == "admin"
		// Check if the requester is a pengguna viewing their own siswa record
		isPenggunaViewingOwn := false
		if e.RequestInfo != nil && e.RequestInfo.Auth != nil && e.RequestInfo.Auth.Collection().Name == "pengguna" {
			// Get the siswa ID linked to the authenticated pengguna
			linkedSiswaId := e.RequestInfo.Auth.GetString("siswa")
			// Check if this siswa record is the one linked to the authenticated user
			if linkedSiswaId == e.Record.Id {
				isPenggunaViewingOwn = true
				log.Println("Pengguna viewing their own siswa record - showing NIS")
			}
		}

		// If not a superuser or admin and not viewing their own record, hide the NIS field
		if !isSuperuser && !isAdmin && !isPenggunaViewingOwn {
			log.Println("Hiding NIS field for non-superuser/admin/non-owner")
			e.Record.Hide("nis")
		}

		return e.Next()
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {

		// GET /api/settings/lateness-threshold - Get current lateness threshold
		se.Router.GET("/api/settings/lateness-threshold", func(e *core.RequestEvent) error {
			threshold := getLatenessThreshold()
			return e.JSON(200, map[string]any{
				"threshold": threshold,
			})
		})

		// POST /api/settings/lateness-threshold - Update lateness threshold (admin only)
		se.Router.POST("/api/settings/lateness-threshold", func(e *core.RequestEvent) error {
			// Get threshold from request body
			var data struct {
				Threshold string `json:"threshold"`
			}
			if err := e.BindBody(&data); err != nil {
				return e.JSON(400, map[string]any{
					"error": "Invalid request body",
				})
			}

			// Validate threshold format (HH:MM)
			if !isValidTimeFormat(data.Threshold) {
				return e.JSON(400, map[string]any{
					"error": "Invalid time format. Use HH:MM (e.g., 07:00)",
				})
			}

			// Save to config file
			if err := setLatenessThreshold(data.Threshold); err != nil {
				return e.JSON(500, map[string]any{
					"error": "Failed to save configuration",
				})
			}

			return e.JSON(200, map[string]any{
				"message":   "Lateness threshold updated",
				"threshold": data.Threshold,
			})
		}).Bind(apis.RequireAuth("_superusers", "admin"))

		// Public profile endpoint - allows fetching student by public_id without auth
		se.Router.GET("/api/profile/{publicId}", func(e *core.RequestEvent) error {
			publicId := e.Request.PathValue("publicId")
			if publicId == "" {
				return e.JSON(400, map[string]any{
					"error": "public_id is required",
				})
			}

			// Find student by public_id
			record, err := app.FindFirstRecordByData("siswa", "public_id", publicId)
			if err != nil {
				return e.JSON(404, map[string]any{
					"error": "Student not found",
				})
			}

			// Return only public-safe fields
			return e.JSON(200, map[string]any{
				"id":             record.Id,
				"public_id":      record.GetString("public_id"),
				"nama":           record.GetString("nama"),
				"kelas":          record.GetString("kelas"),
				"tanggal_lahir":  record.GetString("tanggal_lahir"),
				"avatar":         record.GetString("avatar"),
				"smartphone":     record.GetBool("smartphone"),
				"collectionId":   record.Collection().Id,
				"collectionName": record.Collection().Name,
			})
		})

		se.Router.POST("/api/absensi", func(e *core.RequestEvent) error {
			// Get unique_token from query parameter
			uniqueToken := e.Request.URL.Query().Get("token")
			if uniqueToken == "" {
				return e.JSON(400, map[string]any{
					"error": "Token tidak diberikan",
					"kode":  0,
				})
			}

			// Find pengguna by unique_token
			pengguna, err := app.FindFirstRecordByData("pengguna", "unique_token", uniqueToken)
			if err != nil {
				return e.JSON(404, map[string]any{
					"error": "Token tidak valid",
					"kode":  1,
				})
			}

			// Get the siswa ID from pengguna
			siswaId := pengguna.GetString("siswa")
			if siswaId == "" {
				return e.JSON(400, map[string]any{
					"error": "Pengguna tidak terhubung dengan data siswa",
					"kode":  2,
				})
			}

			// Verify siswa exists
			_, err = app.FindRecordById("siswa", siswaId)
			if err != nil {
				return e.JSON(404, map[string]any{
					"error": "Data siswa tidak ditemukan",
					"kode":  3,
				})
			}

			collection_kehadiran, err := app.FindCollectionByNameOrId("kehadiran")
			if err != nil {
				return e.JSON(500, map[string]any{
					"error": "Gagal mendapatkan koleksi kehadiran",
					"kode":  4,
				})
			}

			// Get lateness threshold from config
			thresholdTime := parseThresholdTime(getLatenessThreshold())
			refWaktu := time.Now()
			refWaktuMasuk := time.Date(refWaktu.Year(), refWaktu.Month(), refWaktu.Day(), thresholdTime.Hour(), thresholdTime.Minute(), 0, 0, refWaktu.Location())

			record_kehadiran, err := app.FindFirstRecordByData("kehadiran", "siswa", siswaId)
			if err == nil {
				if time.Since(record_kehadiran.Get("timestamp_pembuatan").(types.DateTime).Time()).Minutes() < 5 {
					return e.JSON(400, map[string]any{
						"error": "Siswa sudah melakukan absensi dalam 5 menit terakhir",
						"kode":  5,
					})
				}
			}
			newRecord := core.NewRecord(collection_kehadiran)
			newRecord.Set("siswa", siswaId)
			newRecord.Set("jam_masuk", time.Now())

			if time.Now().After(refWaktuMasuk) {
				newRecord.Set("apakah_telat", true)
				newRecord.Set("menit_telat", int(time.Since(refWaktuMasuk).Minutes()))
			} else {
				newRecord.Set("apakah_telat", false)
				newRecord.Set("menit_telat", 0)
			}
			errSave := app.Save(newRecord)

			if errSave != nil {
				return e.JSON(500, map[string]any{
					"error": "Gagal menyimpan data absensi",
					"kode":  4,
				})
			}
			return e.JSON(200, map[string]any{
				"record":  newRecord.Id,
				"message": "Absensi berhasil dicatat",
			})
		}).Bind(apis.RequireAuth("readers"))

		return se.Next()
	})

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

// Helper function to validate time format (HH:MM)
func isValidTimeFormat(timeStr string) bool {
	parts := strings.Split(timeStr, ":")
	if len(parts) != 2 {
		return false
	}

	hour, err1 := strconv.Atoi(parts[0])
	minute, err2 := strconv.Atoi(parts[1])

	if err1 != nil || err2 != nil {
		return false
	}

	return hour >= 0 && hour <= 23 && minute >= 0 && minute <= 59
}

// Helper function to parse threshold time string to time.Time
func parseThresholdTime(threshold string) time.Time {
	// Default to 07:00
	defaultHour, defaultMinute := 7, 0

	if threshold == "" {
		return time.Date(0, 0, 0, defaultHour, defaultMinute, 0, 0, time.Local)
	}

	// Parse HH:MM format
	parts := strings.Split(threshold, ":")
	if len(parts) != 2 {
		log.Printf("Invalid threshold format: %s, using default", threshold)
		return time.Date(0, 0, 0, defaultHour, defaultMinute, 0, 0, time.Local)
	}

	hour, err1 := strconv.Atoi(parts[0])
	minute, err2 := strconv.Atoi(parts[1])

	if err1 != nil || err2 != nil {
		log.Printf("Invalid threshold values: %s, using default", threshold)
		return time.Date(0, 0, 0, defaultHour, defaultMinute, 0, 0, time.Local)
	}

	return time.Date(0, 0, 0, hour, minute, 0, 0, time.Local)
}
