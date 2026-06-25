package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

const (
	outputFile      = "smart_disk.prom"
	tmpSuffix       = ".tmp"
	collectInterval = 15 * time.Second
)

func getTextfileDir() string {
	if dir := os.Getenv("SMARTCTL_TEXTFILE_DIR"); dir != "" {
		return dir
	}
	switch runtime.GOOS {
	case "windows":
		return `C:\Program Files\windows_exporter\textfile_inputs`
	case "darwin":
		return "/usr/local/var/node_exporter/textfile_collector"
	default:
		return "/var/lib/node_exporter/textfile_collector"
	}
}

type Disk struct {
	Name     string
	Device   string
	Driver   string
	Model    string
	Serial   string
	WWN      string
	Firmware string
	IsSSD    bool
	IsNVMe   bool
	IsSAS    bool
	Health   float64
	Status   int // 0=OK, 1=WARNING, 2=CRITICAL

	// Common
	Temperature float64
	PowerOnHrs  float64
	PowerCycles float64

	// NVMe specific
	CriticalWarning      float64
	AvailableSpare       float64
	AvailableSpareThresh float64
	PercentageUsed       float64
	DataUnitsRead        float64
	DataUnitsWritten     float64
	HostReadCommands     float64
	HostWriteCommands    float64
	ControllerBusyTime   float64
	UnsafeShutdowns      float64
	MediaErrors          float64
	ErrorLogEntries      float64
	WarningTempTime      float64
	CriticalTempTime     float64
	WarningTempThresh    float64
	CriticalTempThresh   float64
	TempSensor1          float64
	TempSensor2          float64

	// SATA SSD specific
	// NOTE: WearLevelingValue dan AvailableResvdValue menggunakan kolom VALUE (0-100),
	// bukan RAW_VALUE yang bisa berupa hitungan siklus jutaan.
	WearLevelingValue   float64 // ID 177 kolom VALUE  (0-100, 100=baru)
	AvailableResvdValue float64 // ID 232 kolom VALUE  (0-100, 100=penuh)
	WearLevelingRaw     float64 // ID 177 RAW_VALUE    (jumlah siklus erase, informatif)
	TotalLBAsWritten    float64 // ID 241
	TotalLBAsRead       float64 // ID 242
	EraseFailCountChip  float64 // ID 176
	EraseFailCountTotal float64 // ID 182
	ProgramFailCntTotal float64 // ID 181
	UsedRsvdBlkCntChip  float64 // ID 178
	PowerOffRetract     float64 // ID 192

	// Common SATA (SSD + HDD)
	RawReadErrorRate     float64 // ID 1
	ReallocatedSectors   float64 // ID 5
	PendingSectors       float64 // ID 197
	OfflineUncorrectable float64 // ID 198
	UDMACRCErrors        float64 // ID 199
	RuntimeBadBlock      float64 // ID 183
	ReportedUncorrect    float64 // ID 187
	EndToEndErrors       float64 // ID 184

	// HDD only
	SpinRetryCount float64 // ID 10

	// SAS specific
	HealthStatus            string
	DriveTripTemperature    float64
	ReassignedBlocks        float64
	GrownDefectList         float64
	NonMediumErrors         float64
	ReadUncorrectedErrors   float64
	WriteUncorrectedErrors  float64
	VerifyUncorrectedErrors float64
	InvalidDwordCount       float64
	RunningDisparityErrors  float64
	LossDwordSyncCount      float64
	PhyResetProblemCount    float64
}

func main() {
	textfileDir := getTextfileDir()
	log.Println("Starting SMART exporter service...")
	log.Printf("Collection interval: %v", collectInterval)
	log.Printf("Output directory: %s", textfileDir)
	log.Printf("Platform: %s/%s", runtime.GOOS, runtime.GOARCH)

	if err := os.MkdirAll(textfileDir, 0755); err != nil {
		log.Fatalf("Cannot create output directory %s: %v", textfileDir, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Println("Shutdown signal received, stopping...")
		cancel()
	}()

	collectAndWrite(textfileDir)
	ticker := time.NewTicker(collectInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			collectAndWrite(textfileDir)
		case <-ctx.Done():
			log.Println("Service stopped gracefully")
			return
		}
	}
}

func collectAndWrite(textfileDir string) {
	log.Println("Collecting disk metrics...")
	start := time.Now()
	disks := collectDisks()
	if len(disks) == 0 {
		log.Println("Warning: No disks found")
		return
	}
	log.Printf("Found %d disk(s)", len(disks))
	metrics := buildMetrics(disks)
	if err := atomicWrite(textfileDir, metrics); err != nil {
		log.Printf("Error writing metrics: %v", err)
		return
	}
	log.Printf("Metrics written successfully (took %v)", time.Since(start))
}

type SmartDevice struct {
	Path   string
	Driver string
}

func collectDisks() []Disk {
	out, err := exec.Command("smartctl", "--scan-open").Output()
	if err != nil {
		log.Printf("smartctl --scan-open failed: %v", err)
		return nil
	}
	var devices []SmartDevice
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "#", 2)
		fields := strings.Fields(parts[0])
		if len(fields) > 0 {
			dev := SmartDevice{Path: fields[0]}
			for i := 1; i < len(fields)-1; i++ {
				if fields[i] == "-d" {
					dev.Driver = fields[i+1]
					break
				}
			}
			devices = append(devices, dev)
		}
	}

	var disks []Disk
	for _, dev := range devices {
		if d, ok := readSMART(dev); ok {
			disks = append(disks, d)
		}
	}
	return disks
}

func initDisk() Disk {
	return Disk{
		Temperature: -1, PowerOnHrs: -1, PowerCycles: -1,
		CriticalWarning: -1, AvailableSpare: -1, AvailableSpareThresh: -1, PercentageUsed: -1,
		DataUnitsRead: -1, DataUnitsWritten: -1, HostReadCommands: -1,
		HostWriteCommands: -1, ControllerBusyTime: -1, UnsafeShutdowns: -1,
		MediaErrors: -1, ErrorLogEntries: -1,
		WarningTempTime: -1, CriticalTempTime: -1, WarningTempThresh: -1, CriticalTempThresh: -1,
		TempSensor1: -1, TempSensor2: -1,
		WearLevelingValue: -1, AvailableResvdValue: -1, WearLevelingRaw: -1,
		TotalLBAsWritten: -1, TotalLBAsRead: -1,
		EraseFailCountChip: -1, EraseFailCountTotal: -1,
		ProgramFailCntTotal: -1, UsedRsvdBlkCntChip: -1, PowerOffRetract: -1,
		RawReadErrorRate: -1, ReallocatedSectors: -1, PendingSectors: -1,
		OfflineUncorrectable: -1, UDMACRCErrors: -1, RuntimeBadBlock: -1,
		ReportedUncorrect: -1, EndToEndErrors: -1, SpinRetryCount: -1,
		// SAS
		DriveTripTemperature: -1,
		ReassignedBlocks:     -1, GrownDefectList: -1,
		NonMediumErrors:       -1,
		ReadUncorrectedErrors: -1, WriteUncorrectedErrors: -1, VerifyUncorrectedErrors: -1,
		InvalidDwordCount: -1, RunningDisparityErrors: -1,
		LossDwordSyncCount: -1, PhyResetProblemCount: -1,
	}
}

// isSolidState checks if the device info string indicates a solid-state device.
// Handles various vendor phrasings.
func isSolidState(info string) bool {
	lower := strings.ToLower(info)
	return strings.Contains(lower, "solid state") ||
		strings.Contains(lower, "ssd") ||
		strings.Contains(info, "Flash") // some older drives use this
}

func runSmartctl(dev SmartDevice, args ...string) ([]byte, error) {
	cmdArgs := make([]string, 0, len(args)+3)
	cmdArgs = append(cmdArgs, args...)
	if dev.Driver != "" {
		cmdArgs = append(cmdArgs, "-d", dev.Driver)
	}
	cmdArgs = append(cmdArgs, dev.Path)
	return exec.Command("smartctl", cmdArgs...).CombinedOutput()
}

func readSMART(dev SmartDevice) (Disk, bool) {
	infoOut, _ := runSmartctl(dev, "-i")
	info := string(infoOut)

	isSAS := strings.Contains(info, "Transport protocol:   SAS") ||
		strings.Contains(info, "Vendor:")

	var out string
	if isSAS {
		xOut, err := runSmartctl(dev, "-x")
		if err != nil && len(xOut) == 0 {
			return Disk{}, false
		}
		out = string(xOut)
		if !isSAS {
			isSAS = strings.Contains(out, "SMART Health Status")
		}
	} else {
		aOut, err := runSmartctl(dev, "-A")
		if err != nil && len(aOut) == 0 {
			return Disk{}, false
		}
		out = string(aOut)
	}

	isNVMe := !isSAS && strings.Contains(out, "NVMe")
	isSATASSD := !isNVMe && !isSAS && isSolidState(info)

	d := initDisk()
	d.Device = dev.Path
	d.Driver = dev.Driver
	d.Model = extractInfo(info, `(?:Device Model|Model Number|Product):\s+(.+)`)
	d.Serial = extractInfo(info, `(?i)Serial Number:\s+(.+)`)
	d.WWN = extractInfo(info, `(?:LU WWN Device Id|Logical Unit id):\s+(.+)`)
	d.Firmware = extractInfo(info, `(?:Firmware Version|Revision):\s+(.+)`)
	d.IsNVMe = isNVMe
	d.IsSSD = isNVMe || isSATASSD
	d.IsSAS = isSAS

	identifier := d.Serial
	if identifier == "" {
		identifier = d.WWN
	}
	if identifier == "" && d.Model != "" && d.Driver != "" {
		identifier = d.Model + "_" + d.Driver
	}
	if identifier == "" {
		identifier = d.Device
		if d.Driver != "" {
			identifier += "_" + d.Driver
		}
	}
	d.Name = strings.ReplaceAll(identifier, " ", "_")

	if isNVMe {
		fullText := info + "\n" + out
		d.Temperature = extract(out, `Temperature:\s+(\d+)\s+Celsius`)
		d.CriticalWarning = extractHex(out, `Critical Warning:\s+(0x[0-9a-fA-F]+)`)
		d.PowerOnHrs = extractComma(out, `Power On Hours:\s+([\d,]+)`)
		d.PercentageUsed = extract(out, `Percentage Used:\s+(\d+)%`)
		d.AvailableSpare = extract(out, `Available Spare:\s+(\d+)%`)
		d.AvailableSpareThresh = extract(out, `Available Spare Threshold:\s+(\d+)%`)
		d.DataUnitsRead = extractComma(out, `Data Units Read:\s+([\d,]+)`)
		d.DataUnitsWritten = extractComma(out, `Data Units Written:\s+([\d,]+)`)
		d.HostReadCommands = extractComma(out, `Host Read Commands:\s+([\d,]+)`)
		d.HostWriteCommands = extractComma(out, `Host Write Commands:\s+([\d,]+)`)
		d.ControllerBusyTime = extractComma(out, `Controller Busy Time:\s+([\d,]+)`)
		d.PowerCycles = extractComma(out, `Power Cycles:\s+([\d,]+)`)
		d.UnsafeShutdowns = extractComma(out, `Unsafe Shutdowns:\s+([\d,]+)`)
		d.MediaErrors = extractComma(out, `Media and Data Integrity Errors:\s+([\d,]+)`)
		d.ErrorLogEntries = extractComma(out, `Error Information Log Entries:\s+([\d,]+)`)
		d.WarningTempTime = extractComma(out, `Warning\s+Comp\.\s+Temperature Time:\s+([\d,]+)`)
		d.CriticalTempTime = extractComma(out, `Critical\s+Comp\.\s+Temperature Time:\s+([\d,]+)`)
		d.WarningTempThresh = extract(fullText, `Warning\s+Comp\.\s+Temp\.\s+Threshold:\s+(\d+)\s+Celsius`)
		d.CriticalTempThresh = extract(fullText, `Critical\s+Comp\.\s+Temp\.\s+Threshold:\s+(\d+)\s+Celsius`)
		d.TempSensor1 = extract(out, `Temperature Sensor 1:\s+(\d+)\s+Celsius`)
		d.TempSensor2 = extract(out, `Temperature Sensor 2:\s+(\d+)\s+Celsius`)
	} else if isSAS {
		parseSAS(&d, out)
	} else {
		// Common SATA (SSD + HDD)
		d.Temperature = extractRawValue(out, `194\s+Temperature_Celsius`)
		if d.Temperature < 0 {
			d.Temperature = extractRawValue(out, `190\s+Airflow_Temperature_Cel`)
		}
		d.PowerOnHrs = extractRawValue(out, `9\s+Power_On_Hours`)
		d.PowerCycles = extractRawValue(out, `12\s+Power_Cycle_Count`)
		d.RawReadErrorRate = extractRawValue(out, `1\s+Raw_Read_Error_Rate`)
		d.ReallocatedSectors = extractRawValue(out, `5\s+Reallocated_Sector_Ct`)
		d.PendingSectors = extractRawValue(out, `197\s+Current_Pending_Sector`)
		d.OfflineUncorrectable = extractRawValue(out, `198\s+Offline_Uncorrectable`)
		d.UDMACRCErrors = extractRawValue(out, `199\s+UDMA_CRC_Error_Count`)
		d.RuntimeBadBlock = extractRawValue(out, `183\s+Runtime_Bad_Block`)
		d.ReportedUncorrect = extractRawValue(out, `187\s+Reported_Uncorrect`)
		d.EndToEndErrors = extractRawValue(out, `184\s+End-to-End_Error`)
		d.PowerOffRetract = extractRawValue(out, `192\s+Power-Off_Retract_Count`)

		if isSATASSD {
			// Gunakan VALUE column (kolom 3, index 2) untuk atribut endurance —
			// VALUE adalah skor 0-100 yang distandardisasi vendor, RAW bisa berupa
			// hitungan siklus jutaan yang tidak sebanding antar vendor.
			d.WearLevelingValue = extractValueColumn(out, `177\s+Wear_Leveling_Count`)
			d.WearLevelingRaw = extractRawValue(out, `177\s+Wear_Leveling_Count`)
			d.AvailableResvdValue = extractValueColumn(out, `232\s+Available_Reservd_Space`)
			d.TotalLBAsWritten = extractRawValue(out, `241\s+Total_LBAs_Written`)
			d.TotalLBAsRead = extractRawValue(out, `242\s+Total_LBAs_Read`)
			d.EraseFailCountChip = extractRawValue(out, `176\s+Erase_Fail_Count_Chip`)
			d.EraseFailCountTotal = extractRawValue(out, `182\s+Erase_Fail_Count_Total`)
			d.ProgramFailCntTotal = extractRawValue(out, `181\s+Program_Fail_Cnt_Total`)
			d.UsedRsvdBlkCntChip = extractRawValue(out, `178\s+Used_Rsvd_Blk_Cnt_Chip`)
		} else {
			// HDD only
			d.SpinRetryCount = extractRawValue(out, `10\s+Spin_Retry_Count`)
		}
	}

	d.Health, d.Status = computeHealth(d)
	return d, true
}

// parseSAS mengekstrak atribut SMART dari output smartctl -x untuk disk SAS.
func parseSAS(d *Disk, out string) {
	d.HealthStatus = extractInfo(out, `SMART Health Status:\s+(\w+)`)
	d.Temperature = extract(out, `Current Drive Temperature:\s+(\d+)`)
	d.DriveTripTemperature = extract(out, `Drive Trip Temperature:\s+(\d+)`)

	// Power on hours: "number of hours powered up = 43791.45" -> ambil integer saja
	pohFloat := extract(out, `number of hours powered up\s*=\s*([\d.]+)`)
	if pohFloat >= 0 {
		d.PowerOnHrs = math.Floor(pohFloat)
	}

	d.ReassignedBlocks = extract(out, `Total new blocks reassigned\s*=\s*(\d+)`)
	d.GrownDefectList = extract(out, `Elements in grown defect list:\s+(\d+)`)
	d.NonMediumErrors = extract(out, `Non-medium error count:\s+(\d+)`)

	// Read/write/verify uncorrected errors — ambil angka terakhir dari baris
	d.ReadUncorrectedErrors = extractLineLastNumber(out, `read:`)
	d.WriteUncorrectedErrors = extractLineLastNumber(out, `write:`)
	d.VerifyUncorrectedErrors = extractLineLastNumber(out, `verify:`)

	// PHY counters — jumlahkan seluruh PHY jika ada beberapa
	d.InvalidDwordCount = extractSumAll(out, `Invalid DWORD count\s*=\s*(\d+)`)
	d.RunningDisparityErrors = extractSumAll(out, `Running disparity error count\s*=\s*(\d+)`)
	d.LossDwordSyncCount = extractSumAll(out, `Loss of DWORD synchronization count\s*=\s*(\d+)`)
	d.PhyResetProblemCount = extractSumAll(out, `Phy reset problem count\s*=\s*(\d+)`)
}

// extractLineLastNumber mengekstrak angka terakhir dari baris yang cocok dengan prefix.
// Contoh: "read:   ... uncorrected errors 0" -> 0
func extractLineLastNumber(text, prefix string) float64 {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) {
			re := regexp.MustCompile(`(\d+)\s*$`)
			m := re.FindStringSubmatch(trimmed)
			if len(m) > 1 {
				v, _ := strconv.ParseFloat(m[1], 64)
				return v
			}
		}
	}
	return -1
}

// extractSumAll menjumlahkan semua kemunculan pattern (untuk multi-PHY SAS).
func extractSumAll(text, pattern string) float64 {
	re := regexp.MustCompile(pattern)
	matches := re.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return -1
	}
	var sum float64
	for _, m := range matches {
		if len(m) > 1 {
			v, _ := strconv.ParseFloat(m[1], 64)
			sum += v
		}
	}
	return sum
}

// computeHealth menghitung health percentage berdasarkan tipe disk.
//
// NVMe:
//   - Base: 100 - PercentageUsed (indikator resmi endurance dari controller)
//   - Penalti: AvailableSpare <= Threshold (-30%), MediaErrors (-5% per error)
//   - Critical Warning bitmask dianalisis per-bit, bukan langsung 0
//
// SATA SSD:
//   - Base: AvailableResvdValue (ID 232 kolom VALUE, 100=penuh) karena ini
//     paling konsisten sebagai persentase antar vendor.
//     Fallback: WearLevelingValue (ID 177 kolom VALUE, 100=baru).
//   - Penalti: error attributes yang kritis
//
// SAS:
//   - SMART Health Status OK -> 100%, != OK -> CRITICAL
//   - Warning jika temperature mendekati trip temperature
//   - Critical jika ada reassigned blocks, grown defects, atau uncorrected errors
//
// HDD:
//   - Base: 100%, dikurangi berdasarkan severity masing-masing atribut error.
func computeHealth(d Disk) (health float64, status int) {
	health = 100.0

	switch {
	case d.IsNVMe:
		// PercentageUsed adalah indikator endurance resmi NVMe (dari controller)
		if d.PercentageUsed >= 0 {
			health = 100 - d.PercentageUsed
		}

		// Analisis CriticalWarning per-bit (ini adalah bitmask NVMe spec)
		// bit 0: spare below threshold  -> serius (-30%)
		// bit 1: temperature warning    -> sementara, tidak sebesar spare (-10%)
		// bit 2: NVM subsystem degraded -> sangat serius (-50%)
		// bit 3: media in read-only     -> drive hampir mati (-80%)
		// bit 4: volatile mem backup failed -> serius (-30%)
		if d.CriticalWarning > 0 {
			cw := int(d.CriticalWarning)
			if cw&(1<<0) != 0 {
				health -= 30
			} // spare below threshold
			if cw&(1<<1) != 0 {
				health -= 10
			} // temp warning (sementara)
			if cw&(1<<2) != 0 {
				health -= 50
			} // NVM degraded
			if cw&(1<<3) != 0 {
				health -= 80
			} // read-only mode
			if cw&(1<<4) != 0 {
				health -= 30
			} // volatile mem backup failed
		}

		// AvailableSpare <= Threshold berarti controller sudah warning resmi
		if d.AvailableSpare >= 0 && d.AvailableSpareThresh >= 0 {
			if d.AvailableSpare <= d.AvailableSpareThresh {
				health -= 30
			}
		}

		// Media errors = kerusakan permanen pada sel NAND
		if d.MediaErrors > 0 {
			health -= d.MediaErrors * 5
		}

		if health < 0 {
			health = 0
		}

	case d.IsSAS:
		health = 100
		status = 0

		if d.HealthStatus != "" && d.HealthStatus != "OK" {
			health = 0
			status = 2
			return
		}

		if d.ReadUncorrectedErrors > 0 ||
			d.WriteUncorrectedErrors > 0 ||
			d.VerifyUncorrectedErrors > 0 {
			health = 20
			status = 2
			return
		}

		if d.NonMediumErrors > 0 {
			health = 20
			status = 2
			return
		}

		if d.ReassignedBlocks > 0 || d.GrownDefectList > 0 {
			health = 80
			status = 1
		}

		if d.Temperature >= 0 && d.DriveTripTemperature > 0 {
			if d.Temperature >= d.DriveTripTemperature-5 {
				health = min(health, 70)
				status = max(status, 1)
			}
		}

		if d.InvalidDwordCount > 0 ||
			d.RunningDisparityErrors > 0 ||
			d.LossDwordSyncCount > 100 ||
			d.PhyResetProblemCount > 0 {
			health = min(health, 80)
			status = max(status, 1)
		}

	case d.IsSSD: // SATA SSD
		// ID 232 VALUE: Available Reserved Space (0-100, 100=semua blok cadangan utuh)
		// Ini paling konsisten sebagai persentase health antar vendor.
		if d.AvailableResvdValue >= 0 {
			health = d.AvailableResvdValue
		} else if d.WearLevelingValue >= 0 {
			// Fallback: ID 177 VALUE column (0-100, vendor normalize ke skala ini)
			// Jangan pakai RAW_VALUE — bisa berupa hitungan siklus jutaan.
			health = d.WearLevelingValue
		}
		// Penalti error kritis
		if d.ReallocatedSectors > 0 {
			health -= d.ReallocatedSectors * 2
		}
		if d.PendingSectors > 0 {
			health -= d.PendingSectors * 3
		}
		if d.OfflineUncorrectable > 0 {
			health -= d.OfflineUncorrectable * 5
		}
		if d.ProgramFailCntTotal > 0 {
			health -= d.ProgramFailCntTotal * 3
		}
		if d.EraseFailCountTotal > 0 {
			health -= d.EraseFailCountTotal * 2
		}
		if health < 0 {
			health = 0
		}

	default: // HDD
		if d.ReallocatedSectors > 0 {
			health -= d.ReallocatedSectors * 2
		}
		if d.PendingSectors > 0 {
			health -= d.PendingSectors * 3
		}
		if d.OfflineUncorrectable > 0 {
			health -= d.OfflineUncorrectable * 5
		}
		if d.RuntimeBadBlock > 0 {
			health -= d.RuntimeBadBlock * 4
		}
		if d.ReportedUncorrect > 0 {
			health -= d.ReportedUncorrect * 3
		}
		if d.SpinRetryCount > 0 {
			health -= d.SpinRetryCount * 5
		}
		if d.EndToEndErrors > 0 {
			health -= d.EndToEndErrors * 3
		}
		if d.UDMACRCErrors > 0 && d.UDMACRCErrors < 100 {
			health -= d.UDMACRCErrors * 0.1
		}
		if health < 0 {
			health = 0
		}
	}

	if health < 50 {
		status = 2 // CRITICAL
	} else if health < 80 {
		status = 1 // WARNING
	}
	return
}

func buildMetrics(disks []Disk) string {
	var b strings.Builder

	headers := [][2]string{
		{"disk_health_percent", "Disk health percentage (gauge)"},
		{"disk_status", "Disk status 0=OK 1=WARNING 2=CRITICAL (gauge)"},
		{"disk_temperature_celsius", "Disk temperature in Celsius (gauge)"},
		{"disk_power_on_hours", "Disk power on hours (gauge)"},
		{"disk_power_cycles_total", "Power cycle count (counter)"},
		{"disk_power_off_retract_count", "Power-off retract count (counter)"},
		// NVMe
		{"disk_critical_warning", "Critical warning bitmask NVMe 0=OK (gauge)"},
		{"disk_available_spare_percent", "Available spare percentage NVMe (gauge)"},
		{"disk_available_spare_threshold_percent", "Available spare threshold NVMe (gauge)"},
		{"disk_percentage_used_percent", "Percentage used NVMe (gauge)"},
		{"disk_data_units_read_total", "Data units read NVMe (counter)"},
		{"disk_data_units_written_total", "Data units written NVMe (counter)"},
		{"disk_host_read_commands_total", "Host read commands NVMe (counter)"},
		{"disk_host_write_commands_total", "Host write commands NVMe (counter)"},
		{"disk_controller_busy_time", "Controller busy time NVMe (gauge)"},
		{"disk_unsafe_shutdowns_total", "Unsafe shutdowns NVMe (counter)"},
		{"disk_media_errors_total", "Media and data integrity errors NVMe (counter)"},
		{"disk_error_log_entries_total", "Error information log entries NVMe (counter)"},
		{"disk_warning_temperature_time_minutes_total", "Warning temperature time minutes NVMe (counter)"},
		{"disk_critical_temperature_time_minutes_total", "Critical temperature time minutes NVMe (counter)"},
		{"disk_warning_temperature_threshold_celsius", "Warning temperature threshold NVMe (gauge)"},
		{"disk_critical_temperature_threshold_celsius", "Critical temperature threshold NVMe (gauge)"},
		{"disk_temperature_sensor1_celsius", "Temperature sensor 1 NVMe (gauge)"},
		{"disk_temperature_sensor2_celsius", "Temperature sensor 2 NVMe (gauge)"},
		// SATA SSD
		{"disk_wear_leveling_value", "Wear leveling VALUE score SATA SSD 100=new 0=worn (gauge)"},
		{"disk_wear_leveling_raw", "Wear leveling RAW erase cycle count SATA SSD (gauge)"},
		{"disk_available_reservd_space_value", "Available reserved space VALUE score SATA SSD 100=full (gauge)"},
		{"disk_total_lbas_written_total", "Total LBAs written SATA SSD (counter)"},
		{"disk_total_lbas_read_total", "Total LBAs read SATA SSD (counter)"},
		{"disk_erase_fail_count_chip_total", "Erase fail count chip SATA SSD (counter)"},
		{"disk_erase_fail_count_total_total", "Erase fail count total SATA SSD (counter)"},
		{"disk_program_fail_cnt_total_total", "Program fail count total SATA SSD (counter)"},
		{"disk_used_rsvd_blk_cnt_chip", "Used reserved block count chip SATA SSD (gauge)"},
		// Common SATA
		{"disk_raw_read_error_rate", "Raw read error rate (gauge)"},
		{"disk_reallocated_sectors_total", "Reallocated sectors count (counter)"},
		{"disk_pending_sectors", "Current pending sectors (gauge)"},
		{"disk_offline_uncorrectable", "Offline uncorrectable sectors (gauge)"},
		{"disk_udma_crc_errors_total", "UDMA CRC error count (counter)"},
		{"disk_runtime_bad_block", "Runtime bad block count (gauge)"},
		{"disk_reported_uncorrect_total", "Reported uncorrect errors (counter)"},
		{"disk_end_to_end_errors_total", "End-to-end errors (counter)"},
		// HDD
		{"disk_spin_retry_count_total", "Spin retry count HDD (counter)"},
		// SAS
		{"disk_trip_temperature_celsius", "Drive trip temperature SAS (gauge)"},
		{"disk_reassigned_blocks", "Total new blocks reassigned SAS (gauge)"},
		{"disk_grown_defect_list", "Elements in grown defect list SAS (gauge)"},
		{"disk_non_medium_errors", "Non-medium error count SAS (gauge)"},
		{"disk_read_uncorrected_errors", "Read uncorrected errors SAS (gauge)"},
		{"disk_write_uncorrected_errors", "Write uncorrected errors SAS (gauge)"},
		{"disk_verify_uncorrected_errors", "Verify uncorrected errors SAS (gauge)"},
		{"disk_invalid_dword_count", "Invalid DWORD count SAS (gauge)"},
		{"disk_running_disparity_errors", "Running disparity error count SAS (gauge)"},
		{"disk_loss_dword_sync_count", "Loss of DWORD synchronization count SAS (gauge)"},
		{"disk_phy_reset_problem_count", "Phy reset problem count SAS (gauge)"},
	}
	for _, h := range headers {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", h[0], h[1], h[0])
	}

	for _, d := range disks {
		diskType := "hdd"
		if d.IsNVMe {
			diskType = "nvme"
		} else if d.IsSAS {
			diskType = "sas"
		} else if d.IsSSD {
			diskType = "ssd"
		}
		model := sanitizeLabel(d.Model)
		serial := sanitizeLabel(d.Serial)
		firmware := sanitizeLabel(d.Firmware)
		device := sanitizeLabel(d.Device)
		driver := sanitizeLabel(d.Driver)

		fmt.Fprintf(&b, "disk_health_percent{disk=%q,device=%q,driver=%q,type=%q,model=%q,serial=%q,firmware=%q} %.2f\n",
			d.Name, device, driver, diskType, model, serial, firmware, d.Health)
		fmt.Fprintf(&b, "disk_status{disk=%q,device=%q,driver=%q,model=%q,serial=%q} %d\n", d.Name, device, driver, model, serial, d.Status)

		w := func(metric string, val float64) {
			if val >= 0 {
				fmt.Fprintf(&b, "%s{disk=%q,device=%q,driver=%q,model=%q,serial=%q} %.0f\n", metric, d.Name, device, driver, model, serial, val)
			}
		}

		w("disk_temperature_celsius", d.Temperature)
		w("disk_power_on_hours", d.PowerOnHrs)
		w("disk_power_cycles_total", d.PowerCycles)
		w("disk_power_off_retract_count", d.PowerOffRetract)
		// NVMe
		w("disk_critical_warning", d.CriticalWarning)
		w("disk_available_spare_percent", d.AvailableSpare)
		w("disk_available_spare_threshold_percent", d.AvailableSpareThresh)
		w("disk_percentage_used_percent", d.PercentageUsed)
		w("disk_data_units_read_total", d.DataUnitsRead)
		w("disk_data_units_written_total", d.DataUnitsWritten)
		w("disk_host_read_commands_total", d.HostReadCommands)
		w("disk_host_write_commands_total", d.HostWriteCommands)
		w("disk_controller_busy_time", d.ControllerBusyTime)
		w("disk_unsafe_shutdowns_total", d.UnsafeShutdowns)
		w("disk_media_errors_total", d.MediaErrors)
		w("disk_error_log_entries_total", d.ErrorLogEntries)
		w("disk_warning_temperature_time_minutes_total", d.WarningTempTime)
		w("disk_critical_temperature_time_minutes_total", d.CriticalTempTime)
		w("disk_warning_temperature_threshold_celsius", d.WarningTempThresh)
		w("disk_critical_temperature_threshold_celsius", d.CriticalTempThresh)
		w("disk_temperature_sensor1_celsius", d.TempSensor1)
		w("disk_temperature_sensor2_celsius", d.TempSensor2)
		// SATA SSD
		w("disk_wear_leveling_value", d.WearLevelingValue)
		w("disk_wear_leveling_raw", d.WearLevelingRaw)
		w("disk_available_reservd_space_value", d.AvailableResvdValue)
		w("disk_total_lbas_written_total", d.TotalLBAsWritten)
		w("disk_total_lbas_read_total", d.TotalLBAsRead)
		w("disk_erase_fail_count_chip_total", d.EraseFailCountChip)
		w("disk_erase_fail_count_total_total", d.EraseFailCountTotal)
		w("disk_program_fail_cnt_total_total", d.ProgramFailCntTotal)
		w("disk_used_rsvd_blk_cnt_chip", d.UsedRsvdBlkCntChip)
		// Common SATA
		w("disk_raw_read_error_rate", d.RawReadErrorRate)
		w("disk_reallocated_sectors_total", d.ReallocatedSectors)
		w("disk_pending_sectors", d.PendingSectors)
		w("disk_offline_uncorrectable", d.OfflineUncorrectable)
		w("disk_udma_crc_errors_total", d.UDMACRCErrors)
		w("disk_runtime_bad_block", d.RuntimeBadBlock)
		w("disk_reported_uncorrect_total", d.ReportedUncorrect)
		w("disk_end_to_end_errors_total", d.EndToEndErrors)
		// HDD
		w("disk_spin_retry_count_total", d.SpinRetryCount)
		// SAS
		w("disk_trip_temperature_celsius", d.DriveTripTemperature)
		w("disk_reassigned_blocks", d.ReassignedBlocks)
		w("disk_grown_defect_list", d.GrownDefectList)
		w("disk_non_medium_errors", d.NonMediumErrors)
		w("disk_read_uncorrected_errors", d.ReadUncorrectedErrors)
		w("disk_write_uncorrected_errors", d.WriteUncorrectedErrors)
		w("disk_verify_uncorrected_errors", d.VerifyUncorrectedErrors)
		w("disk_invalid_dword_count", d.InvalidDwordCount)
		w("disk_running_disparity_errors", d.RunningDisparityErrors)
		w("disk_loss_dword_sync_count", d.LossDwordSyncCount)
		w("disk_phy_reset_problem_count", d.PhyResetProblemCount)
	}

	return b.String()
}

func sanitizeLabel(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), `"`, `'`)
}

func atomicWrite(dir, data string) error {
	finalPath := filepath.Join(dir, outputFile)
	tmpPath := finalPath + tmpSuffix
	if err := os.WriteFile(tmpPath, []byte(data), 0644); err != nil {
		return err
	}
	return os.Rename(tmpPath, finalPath)
}

func extract(text, pattern string) float64 {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		v, _ := strconv.ParseFloat(m[1], 64)
		return v
	}
	return -1
}

func extractComma(text, pattern string) float64 {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		clean := strings.ReplaceAll(m[1], ",", "")
		v, _ := strconv.ParseFloat(clean, 64)
		return v
	}
	return -1
}

// extractRawValue mengambil kolom RAW_VALUE (kolom ke-10, index 9) dari baris atribut SMART.
// Format baris: ID# ATTRIBUTE_NAME FLAG VALUE WORST THRESH TYPE UPDATED WHEN_FAILED RAW_VALUE
func extractRawValue(text, attrPattern string) float64 {
	for _, line := range strings.Split(text, "\n") {
		if matched, _ := regexp.MatchString(attrPattern, line); matched {
			fields := strings.Fields(line)
			if len(fields) >= 10 {
				rawValue := fields[9]
				// Handle "33 (Min/Max 20/38)" — ambil angka pertama saja
				if idx := strings.Index(rawValue, "("); idx > 0 {
					rawValue = strings.TrimSpace(rawValue[:idx])
				}
				if v, err := strconv.ParseFloat(rawValue, 64); err == nil {
					return v
				}
			}
		}
	}
	return -1
}

// extractValueColumn mengambil kolom VALUE (kolom ke-4, index 3) dari baris atribut SMART.
// Kolom VALUE adalah skor 0-100 yang distandardisasi oleh vendor — lebih bermakna
// sebagai persentase health dibanding RAW_VALUE yang bisa berupa hitungan siklus jutaan.
// Format baris: ID# ATTRIBUTE_NAME FLAG VALUE WORST THRESH TYPE UPDATED WHEN_FAILED RAW_VALUE
//
//	[0]  [1]            [2]  [3]   [4]   [5]   [6]  [7]     [8]         [9]
func extractValueColumn(text, attrPattern string) float64 {
	for _, line := range strings.Split(text, "\n") {
		if matched, _ := regexp.MatchString(attrPattern, line); matched {
			fields := strings.Fields(line)
			if len(fields) >= 10 {
				if v, err := strconv.ParseFloat(fields[3], 64); err == nil {
					return v
				}
			}
		}
	}
	return -1
}

func extractInfo(text, pattern string) string {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func extractHex(text, pattern string) float64 {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(text)
	if len(m) > 1 {
		v, err := strconv.ParseInt(strings.TrimPrefix(m[1], "0x"), 16, 64)
		if err == nil {
			return float64(v)
		}
	}
	return -1
}
