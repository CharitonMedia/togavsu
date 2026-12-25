package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestPRDDefaults(t *testing.T) {
	if err := settings.ValidateCatalog(); err != nil {
		t.Fatal(err)
	}
	patterns, _ := json.Marshal([]string{`^\d{2}[A-Z]{2}-[A-Z]{2}\d+$`})
	roles, _ := json.Marshal([]string{
		"client", "opposing party", "opposing counsel", "prosecutor", "judge", "expert",
		"witness", "co-counsel", "guardian ad litem", "referrer", "officer", "authorized user",
	})
	markers, _ := json.Marshal([]string{"Pro bono", "Zero fee", "Also asked about"})
	folders, _ := json.Marshal([]string{"Correspondence", "Pleadings", "Discovery", "Evidence", "Client documents", "Billing", "Notes"})
	want := map[string]string{
		"lawpay.emergency_fee_cents": "50000",
		"lawpay.consult_fee_cents":   "17500",
		"lawpay.consult_fee_enabled": "true",

		"lawpay.min_deposit_cents":         "100",
		"lawpay.max_deposit_cents":         "5000000",
		"lawpay.pay_session_minutes":       "30",
		"lawpay.webhook_token":             "",
		"lawpay.missed_charge_email_extra": "",

		"payments.autopay_enabled":             "true",
		"payments.autopay_default_cap_cents":   "500000",
		"payments.autopay_authorization_text":  settings.AutopayAuthorizationText,
		"payments.autopay_apply_to_invoice":    "false",
		"payments.plan_allow_operating":        "false",
		"payments.plan_allow_staff_enrollment": "true",
		"payments.plan_authorization_text":     settings.PlanAuthorizationText,
		"payments.plan_poll_minutes":           "60",
		"payments.plan_failure_notify":         "responsible_attorney_and_admins",

		"firm.matter_number_format":                            "YYYY-NNNN",
		"security.totp_required.admin":                         "false",
		"security.totp_required.attorney":                      "false",
		"security.totp_required.staff":                         "false",
		"security.totp_required.accountant":                    "false",
		"security.totp_required.client":                        "false",
		"security.idle_timeout":                                "12h0m0s",
		"security.lockout_attempts":                            "5",
		"security.lockout_length":                              "15m0s",
		"security.api_rate_per_minute":                         "600",
		"client_access.days_after_close":                       "14",
		"practice.case_number_patterns":                        string(patterns),
		"practice.conflict_score_minimum":                      "60",
		"practice.conflict_additional_names_max":               "20",
		"practice.conflict_name_max_chars":                     "200",
		"practice.party_roles":                                 string(roles),
		"practice.markers":                                     string(markers),
		"billing.timers_active_max":                            "3",
		"billing.time_increment_minutes":                       "6",
		"billing.expense_markup_percent":                       "0",
		"billing.expense_markup_enabled":                       "false",
		"billing.expense_markup_show_on_invoice":               "false",
		"billing.payment_terms_days":                           "30",
		"billing.grace_period_days":                            "15",
		"billing.late_interest_enabled":                        "false",
		"trust.evergreen_minimum_cents":                        "",
		"trust.reconciliation_reminder_day":                    "5",
		"trust.recon_match_days":                               "5",
		"trust.recon_signoff_roles":                            "attorney,staff,admin",
		"trust.recon_allow_unbalanced_signoff":                 "true",
		"calendar.deadline_reminder_days":                      "7,1",
		"calendar.event_reminder_days":                         "1",
		"calendar.available_dates_range_months":                "3",
		"calendar.available_dates_purpose":                     "one day trial",
		"calendar.available_dates_title":                       "AVAILABLE DATES FOR HEARING",
		"calendar.sync_writes_paused":                          "false",
		"calendar.sync_poll_minutes":                           "5",
		"calendar.sync_push":                                   "false",
		"calendar.sync_users_choose":                           "true",
		"calendar.sync_detail":                                 "title_and_matter",
		"calendar.sync_protected_kinds":                        "court_date,deadline",
		"calendar.sync_window_days":                            "365",
		"calendar.sync_window_back_days":                       "30",
		"files.default_backend":                                "local_disk",
		"files.encrypt_local_disk":                             "true",
		"files.encrypt_network":                                "true",
		"files.encrypt_s3":                                     "true",
		"files.encrypt_dropbox":                                "true",
		"files.backup_scope":                                   "all",
		"files.max_upload_bytes":                               "2147483648",
		"files.upload_chunk_bytes":                             "8388608",
		"files.default_folders":                                string(folders),
		"files.drop_steady_seconds":                            "30",
		"files.share_link_minutes":                             "60", // batch 3 PRD CORE-44
		"editor.lawcraft_commit":                               "3b0d76e06eb780ea6c1b70fe42f8a818380a6f94",
		"editor.lock_timeout":                                  "5m0s",
		"editor.max_runs":                                      "2",
		"editor.run_timeout":                                   "1m0s",
		"editor.run_memory_bytes":                              "1073741824",
		"editor.pdf_previews":                                  "true",
		"doctender.enabled":                                    "true",
		"doctender.naming_pattern":                             "<clientlast>-<matter#>-<what-it-is>-<doc-date>.<ext>",
		"doctender.review_confidence":                          "0.955",
		"doctender.laya_url":                                   "",
		"doctender.court_email_domains":                        "",
		"doctender.photo_quiet":                                "10m0s",
		"doctender.retry_schedule":                             `["0s","1m0s","10m0s","1h0m0s"]`,
		"doctender.review_recipients":                          "admins",
		"doctender.daily_notice_time":                          "07:00",
		"doctender.daily_notice_retry":                         "1h0m0s",
		"doctender.daily_notice_overdue":                       "26h0m0s",
		"doctender.lease_timeout":                              "15m0s",
		"doctender.max_attempts":                               "3",
		"doctender.edit_settle":                                "2m0s",
		"doctender.audio_max_gap":                              "30s",
		"doctender.audio_check_window":                         "5m0s",
		"doctender.video_frame_interval":                       "1s",
		"doctender.video_segment":                              "2m0s",
		"doctender.provider_down_threshold":                    "1h0m0s",
		"home.max_saved_layouts":                               "10",
		"search.min_chars":                                     "2",
		"search.delay":                                         "180ms",
		"search.hits_all":                                      "5",
		"search.hits_scope":                                    "8",
		"search.excerpt_chars":                                 "120",
		"activity.window_days":                                 "30",
		"activity.page_size":                                   "100",
		"notes.page_size":                                      "25",
		"mail.problem_recipients":                              "admins",
		"notifications.defaults":                               `{"email":["trust_flag","deadline_reminder","court_calendar","update_failure","module_alert","module_egress_denied"],"email_locked":["trust_flag"],"in_app":["trust_flag","deadline_reminder","court_calendar","replenishment","matter_assignment","pasu_task","update_failure","module_alert","module_egress_denied"]}`,
		"appearance.staff_portal_label":                        "Staff portal",
		"appearance.mode":                                      "device",
		"pasu.kanban_inbox_enabled":                            "true",
		"pasu.bots_enabled":                                    "true",
		"pasu.chat_enabled":                                    "true",
		"ai.timeout":                                           "30s",
		"ai.labeling_model":                                    "gpt-6.1-sol",
		"ai.categorizing_model":                                "gpt-6.1-sol",
		"modules.marketplace_address":                          "https://marketplace.togavsu.com",
		"modules.alert_check":                                  "daily",
		"modules.inbound_webhook_max_bytes":                    "1048576",
		"modules.inbound_webhook_rate_per_minute":              "120",
		"modules.service_call_limit.createContact":             "120",
		"modules.service_call_limit.getContact":                "120",
		"modules.service_call_limit.listContact":               "120",
		"modules.service_call_limit.createContactEmail":        "120",
		"modules.service_call_limit.updateContactEmail":        "120",
		"modules.service_call_limit.getContactEmail":           "120",
		"modules.service_call_limit.listContactEmail":          "120",
		"modules.service_call_limit.createContactPhone":        "120",
		"modules.service_call_limit.updateContactPhone":        "120",
		"modules.service_call_limit.getContactPhone":           "120",
		"modules.service_call_limit.listContactPhone":          "120",
		"modules.service_call_limit.createMatter":              "120",
		"modules.service_call_limit.createMatterParty":         "120",
		"modules.service_call_limit.getMatter":                 "120",
		"modules.service_call_limit.listMatter":                "120",
		"modules.service_call_limit.runConflictCheck":          "120",
		"modules.service_call_limit.createConflictRecord":      "120",
		"modules.service_call_limit.getCounty":                 "120",
		"modules.service_call_limit.markFileStatus":            "120",
		"modules.service_call_limit.getConflictCheck":          "120",
		"modules.service_call_limit.createCalendarEvent":       "120",
		"modules.service_call_limit.updateCalendarEvent":       "120",
		"modules.service_call_limit.deleteCalendarEvent":       "120",
		"modules.service_call_limit.listCalendarEvent":         "120",
		"modules.service_call_limit.previewAvailableDates":     "120",
		"modules.service_call_limit.createDeadline":            "120",
		"modules.service_call_limit.updateDeadline":            "120",
		"modules.service_call_limit.createNote":                "120",
		"modules.service_call_limit.listMatterTimeline":        "120",
		"modules.service_call_limit.listFileRenditions":        "120",
		"modules.service_call_limit.downloadFileRendition":     "120",
		"modules.public_page_rate_per_minute":                  "60",
		"modules.public_page_max_bytes":                        "10485760",
		"modules.service_call_limit.getNote":                   "120",
		"modules.service_call_limit.listNote":                  "120",
		"modules.service_call_limit.listFile":                  "120",
		"modules.service_call_limit.getDeadline":               "120",
		"modules.service_call_limit.listDeadline":              "120",
		"modules.service_call_limit.getCalendarEvent":          "120",
		"modules.service_call_limit.listMatterParty":           "120",
		"modules.service_call_limit.getMatterParty":            "120",
		"modules.service_call_limit.getFirmProfile":            "120",
		"modules.service_call_limit.listUserDirectory":         "120",
		"modules.service_call_limit.listContactAddress":        "120",
		"modules.service_call_limit.getContactAddress":         "120",
		"modules.service_call_limit.createContactAddress":      "120",
		"modules.service_call_limit.listPartyRole":             "120",
		"modules.service_call_limit.getPartyRole":              "120",
		"modules.service_call_limit.listCustomFieldDefinition": "120",
		"modules.service_call_limit.getCustomFieldDefinition":  "120",
		"modules.service_call_limit.listSettings":              "120",
		"modules.service_call_limit.getSetting":                "120",
		"modules.contract_call_max_bytes":                      "26214400",
		"modules.staff_banner_order":                           "[]",
		"updates.window_start":                                 "02:00",
		"updates.window_end":                                   "04:00",
		"backups.nightly_time":                                 "01:00",
		"backups.local_retention_days":                         "30",
		"backups.test_restore_day":                             "1",
		"backups.log_retention_days":                           "400",
		"api.webhook_attempts":                                 "8",
		"api.webhook_window_hours":                             "24",
		"llms.show_firm_name":                                  "true",
		"payments.processor_pending_grant_days":                "30",
	}
	got := map[string]string{}
	for _, def := range settings.Definitions() {
		if def.Help == "" || def.Tab == "" {
			t.Fatal(def.Key)
		}
		if def.PRD {
			got[def.Key] = def.Default
		}
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s got %q want %q", key, got[key], value)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("unexpected PRD setting %s=%q", key, got[key])
		}
	}
	reg, err := settings.New(settings.NewMemory(), nopAudit{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"trust.append_only", "audit.retention_days", "trust.block_below_zero", "updates.release_signing_key"} {
		if _, err := reg.Get(context.Background(), key); !errors.Is(err, settings.ErrUnknown) {
			t.Fatalf("%s should not be a setting: %v", key, err)
		}
	}
}

type nopAudit struct{}

func (nopAudit) SettingChanged(context.Context, settings.Change) error { return nil }
