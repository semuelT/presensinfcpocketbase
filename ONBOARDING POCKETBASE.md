# Onboarding: Sistem Presensi NFC dengan PocketBase

Dokumen ini menjelaskan arsitektur dan implementasi backend sistem presensi berbasis NFC yang dibangun di atas [PocketBase](https://pocketbase.io/).

---

## Gambaran Umum

Proyek ini merupakan aplikasi backend **Go** yang memperluas fungsionalitas PocketBase dengan endpoint API kustom untuk sistem **presensi siswa menggunakan NFC**. PocketBase bertindak sebagai database, autentikasi, dan file storage, sementara kode kustom menambahkan logika bisnis spesifik seperti pencatatan kehadiran, deteksi keterlambatan, dan manajemen konfigurasi.

**Stack teknologi:**
- **Bahasa:** Go 1.25+
- **Framework:** PocketBase v0.36.1
- **Module:** `samT/nfcabacksys`

---

## Struktur Proyek

```
presensinfcpocketbase/
├── main.go          # Entry point, semua logika kustom
├── config.json      # Konfigurasi runtime (threshold keterlambatan)
├── go.mod           # Dependency Go
├── pb_data/         # Data PocketBase (database, storage, backup)
│   ├── backups/
│   └── storage/
└── public/          # Static files yang di-serve oleh PocketBase
```

---

## Koleksi Database (Collections)

Aplikasi ini menggunakan koleksi-koleksi berikut di PocketBase:

| Koleksi | Deskripsi |
|---|---|
| `siswa` | Data siswa (nama, NIS, kelas, tanggal lahir, avatar, dll.) |
| `pengguna` | Akun pengguna yang terhubung ke siswa, menyimpan `unique_token` untuk NFC |
| `kehadiran` | Catatan presensi harian siswa |
| `readers` | Collection auth untuk perangkat pembaca NFC |
| `admin` | Collection auth untuk pengguna admin |
| `_superusers` | Collection auth bawaan PocketBase untuk superuser |

### Relasi Penting

```
pengguna ──→ siswa (field: siswa)
kehadiran ──→ siswa (field: siswa)
pengguna.unique_token ←── digunakan oleh perangkat NFC (readers)
```

---

## Konfigurasi (`config.json`)

File `config.json` menyimpan konfigurasi runtime yang dapat diubah tanpa restart aplikasi.

```json
{
  "lateness_threshold": "07:00"
}
```

| Field | Format | Deskripsi |
|---|---|---|
| `lateness_threshold` | `HH:MM` | Jam batas masuk; siswa yang tap setelah waktu ini dianggap terlambat |

Konfigurasi dibaca dengan **read-write mutex** (`sync.RWMutex`) sehingga aman untuk concurrent access. Jika file tidak ditemukan saat startup, file akan dibuat otomatis dengan nilai default `07:00`.

---

## Endpoint API Kustom

### 1. `GET /api/settings/lateness-threshold`

Mengambil nilai batas keterlambatan saat ini.

- **Auth:** Tidak diperlukan (publik)
- **Response:**
  ```json
  { "threshold": "07:00" }
  ```

---

### 2. `POST /api/settings/lateness-threshold`

Memperbarui batas keterlambatan dan menyimpannya ke `config.json`.

- **Auth:** Wajib — `_superusers` atau `admin`
- **Request body:**
  ```json
  { "threshold": "07:30" }
  ```
- **Validasi:** Format harus `HH:MM` dengan jam 0–23 dan menit 0–59
- **Response sukses:**
  ```json
  { "message": "Lateness threshold updated", "threshold": "07:30" }
  ```

---

### 3. `GET /api/profile/{publicId}`

Mengambil profil publik siswa berdasarkan `public_id` tanpa autentikasi.

- **Auth:** Tidak diperlukan (publik)
- **Path param:** `publicId` — nilai field `public_id` pada record siswa
- **Response:** Hanya field yang aman untuk publik:
  ```json
  {
    "id": "...",
    "public_id": "...",
    "nama": "...",
    "kelas": "...",
    "tanggal_lahir": "...",
    "avatar": "...",
    "smartphone": false,
    "collectionId": "...",
    "collectionName": "siswa"
  }
  ```
- **Field `nis` tidak dikembalikan** di endpoint ini.

---

### 4. `POST /api/absensi`

Endpoint utama untuk mencatat presensi siswa melalui tap NFC.

- **Auth:** Wajib — collection `readers` (akun perangkat NFC)
- **Query param:** `?token=<unique_token>` — token unik yang tertanam di tag NFC siswa

#### Alur Proses

```
1. Baca token dari query parameter
2. Cari pengguna berdasarkan unique_token
3. Ambil siswa_id dari pengguna
4. Verifikasi siswa ada di database
5. Cek cooldown: tolak jika absensi terakhir < 5 menit yang lalu
6. Bandingkan waktu saat ini dengan lateness_threshold
7. Simpan record kehadiran baru
```

#### Field yang Disimpan ke Koleksi `kehadiran`

| Field | Tipe | Keterangan |
|---|---|---|
| `siswa` | Relasi | ID siswa yang melakukan presensi |
| `jam_masuk` | DateTime | Waktu tap NFC |
| `apakah_telat` | Boolean | `true` jika tap setelah threshold |
| `menit_telat` | Integer | Selisih menit dari threshold (0 jika tepat waktu) |

#### Kode Error Response

| Kode | HTTP | Penyebab |
|---|---|---|
| `0` | 400 | Token tidak diberikan |
| `1` | 404 | Token tidak valid / tidak ditemukan |
| `2` | 400 | Pengguna tidak terhubung ke data siswa |
| `3` | 404 | Data siswa tidak ditemukan |
| `4` | 500 | Gagal mengambil koleksi atau menyimpan record |
| `5` | 400 | Cooldown 5 menit — siswa sudah absen baru-baru ini |

---

## Field Hooks (`OnRecordEnrich`)

Hook `OnRecordEnrich` pada koleksi `siswa` menyembunyikan field `nis` (Nomor Induk Siswa) dari respons API secara selektif berdasarkan identitas pemanggil:

| Pemanggil | Dapat Melihat `nis`? |
|---|---|
| `_superusers` | Ya |
| `admin` | Ya |
| `pengguna` (pemilik record) | Ya |
| Semua lainnya | Tidak — field disembunyikan |

Logika ini melindungi data sensitif NIS agar tidak bisa diakses secara sembarangan melalui API publik.

---

## Helper Functions

| Fungsi | Deskripsi |
|---|---|
| `loadConfig()` | Membaca `config.json`, membuat file default jika belum ada |
| `saveConfigUnsafe()` | Menulis config ke file (harus dipanggil saat lock dipegang) |
| `getLatenessThreshold()` | Membaca threshold dengan read-lock |
| `setLatenessThreshold(s)` | Menulis threshold baru dengan write-lock dan simpan ke file |
| `isValidTimeFormat(s)` | Memvalidasi string format `HH:MM` |
| `parseThresholdTime(s)` | Mengubah string `HH:MM` menjadi `time.Time` untuk perbandingan |

---

## Menjalankan Aplikasi

```bash
# Build
go build -o nfcabacksys .

# Jalankan (serve di port default 8090)
./nfcabacksys serve

# Atau langsung dengan go run
go run main.go serve
```

Setelah berjalan, PocketBase Admin UI dapat diakses di: `http://localhost:8090/_/`

---

## Catatan untuk Pengembang

- **Cooldown absensi** saat ini di-hardcode selama **5 menit**. Pertimbangkan untuk memindahkannya ke `config.json` jika perlu fleksibilitas.
- **`timestamp_pembuatan`** adalah field bawaan PocketBase (`created`) yang digunakan untuk cek cooldown.
- Endpoint `POST /api/absensi` didesain untuk dipanggil oleh firmware perangkat NFC reader yang sudah ter-autentikasi sebagai `readers`.
- File `config.json` tidak boleh dihapus saat runtime; namun jika terhapus, akan dibuat ulang dengan nilai default `07:00` pada request pertama yang membaca config.
