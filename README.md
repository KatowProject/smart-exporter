# smart-exporter

Extensible Prometheus exporter for custom metrics, hardware health, storage, servers, and manufacturing systems. It periodically collects SMART disk metrics via `smartctl` and writes them as textfile metrics for `node_exporter` or `windows_exporter` to consume.

### Supported Hardware
- NVMe SSDs
- SATA SSDs
- SATA HDDs
- SAS Drives

### Supported Operating Systems
- **Windows** (amd64, arm64)
- **Linux** (amd64, arm64, armv7)
- **macOS** (amd64, arm64)

## Prerequisites

- **smartmontools**: `smartctl` must be installed and accessible in the system's PATH.

## Configuration

The exporter runs every 15 seconds and writes to a standard textfile collector directory. It automatically detects the operating system to determine the default output directory:

- **Windows**: `C:\Program Files\windows_exporter\textfile_inputs`
- **Linux**: `/var/lib/node_exporter/textfile_collector`
- **macOS**: `/usr/local/var/node_exporter/textfile_collector`

You can override the output directory by setting the `SMARTCTL_TEXTFILE_DIR` environment variable before starting the service.

The metrics are written to a file named `smart_disk.prom` inside the configured directory.

## Exported Metrics

The exporter provides a comprehensive set of SMART metrics categorized by drive type. All metrics include standard labels like `disk`, `device`, `driver`, `model`, `serial`, and `firmware`.

### Common Metrics
- `disk_health_percent`: Overall disk health percentage (0-100)
- `disk_status`: High-level disk status (0=OK, 1=WARNING, 2=CRITICAL)
- `disk_temperature_celsius`: Current disk temperature
- `disk_power_on_hours`: Total power-on hours
- `disk_power_cycles_total`: Power cycle count
- `disk_power_off_retract_count`: Power-off retract count

### NVMe Specific
- `disk_critical_warning`: Critical warning bitmask (0 = OK)
- `disk_available_spare_percent` / `disk_available_spare_threshold_percent`
- `disk_percentage_used_percent`: Percentage used indicator
- `disk_data_units_read_total` / `disk_data_units_written_total`
- `disk_host_read_commands_total` / `disk_host_write_commands_total`
- `disk_controller_busy_time`: Controller busy time
- `disk_unsafe_shutdowns_total`: Unsafe shutdowns count
- `disk_media_errors_total`: Media and data integrity errors
- `disk_error_log_entries_total`: Error information log entries
- `disk_warning_temperature_time_minutes_total` / `disk_critical_temperature_time_minutes_total`
- `disk_warning_temperature_threshold_celsius` / `disk_critical_temperature_threshold_celsius`
- `disk_temperature_sensor1_celsius` / `disk_temperature_sensor2_celsius`

### SATA SSD Specific
- `disk_wear_leveling_value` / `disk_wear_leveling_raw`
- `disk_available_reservd_space_value`: Available reserved space VALUE score (100 = full)
- `disk_total_lbas_written_total` / `disk_total_lbas_read_total`
- `disk_erase_fail_count_chip_total` / `disk_erase_fail_count_total_total`
- `disk_program_fail_cnt_total_total`
- `disk_used_rsvd_blk_cnt_chip`

### Common SATA (SSD & HDD)
- `disk_raw_read_error_rate`
- `disk_reallocated_sectors_total`
- `disk_pending_sectors`
- `disk_offline_uncorrectable`
- `disk_udma_crc_errors_total`
- `disk_runtime_bad_block`
- `disk_reported_uncorrect_total`
- `disk_end_to_end_errors_total`

### HDD Specific
- `disk_spin_retry_count_total`

### SAS Specific
- `disk_trip_temperature_celsius`
- `disk_reassigned_blocks`
- `disk_grown_defect_list`
- `disk_non_medium_errors`
- `disk_read_uncorrected_errors` / `disk_write_uncorrected_errors` / `disk_verify_uncorrected_errors`
- `disk_invalid_dword_count`
- `disk_running_disparity_errors`
- `disk_loss_dword_sync_count`
- `disk_phy_reset_problem_count`

## Setup as a Background Service

To ensure the exporter runs continuously in the background and starts on boot, you should configure it as a service.

### Windows

You can install the service using the built-in `sc` command or a third-party tool like [NSSM](http://nssm.cc/).

#### Option 1: Using SC (Built-in)
Open an Administrator PowerShell or Command Prompt and run:
```cmd
sc create smart-exporter binPath= "C:\Path\To\smart-exporter.exe" start= auto
sc start smart-exporter
```
To set environment variables with `sc`, it requires editing the registry, so Option 2 is generally recommended if you need to set `SMARTCTL_TEXTFILE_DIR`.

#### Option 2: Using NSSM (Recommended)
NSSM provides an easy-to-use GUI for managing services and environment variables.
1. Download and extract `nssm.exe`.
2. Open an Administrator command prompt and run:
   ```cmd
   nssm install smart-exporter "C:\Path\To\smart-exporter.exe"
   ```
3. (Optional) To set a custom directory, go to the **Environment** tab in the NSSM GUI and add: `SMARTCTL_TEXTFILE_DIR=C:\Your\Custom\Path`
4. Click **Install service**.
5. Start the service:
   ```cmd
   nssm start smart-exporter
   ```

### Linux (Systemd)

Create a systemd service file at `/etc/systemd/system/smart-exporter.service`:

```ini
[Unit]
Description=SMART Disk Exporter for Prometheus
After=network.target

[Service]
Type=simple
User=root
# smartctl typically requires root privileges to read raw disk data
Environment=SMARTCTL_TEXTFILE_DIR=/var/lib/node_exporter/textfile_collector
ExecStart=/usr/local/bin/smart-exporter
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

Reload systemd, enable, and start the service:
```bash
sudo systemctl daemon-reload
sudo systemctl enable smart-exporter
sudo systemctl start smart-exporter
```

## Troubleshooting

- **No metrics generated**: Ensure the directory exists and the service has permission to write to it.
- **smartctl errors**: Ensure `smartctl` is installed and the service is running with Administrator/root privileges, which are typically required to read hardware disk information.
