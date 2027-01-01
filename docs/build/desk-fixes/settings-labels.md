# Settings labels (desk fix 1)

Patrick's report from testing 1.0 on Desk: the admin Settings page leads every row with the code key
(`firm.address`) instead of a name a person reads ("Firm Mailing Address"). Every setting gets a plain
label, shown first. The key stays as the setting's identifier everywhere else (URLs, forms, API, audit log).

Use these labels exactly as written, in sentence case: only the first word, acronyms (API, AI, URL, PDF, SMTP) and names (LawPay, Togavsu, LawCraft, Doc Tender) are capitalized. A label stays a few words; the help line under it carries the detail (review notes, Dec 7, 2026).

| Key | Label |
|---|---|
| firm.name | Firm name |
| firm.short_name | Short name |
| firm.address | Firm mailing address |
| firm.phone | Firm phone |
| firm.email | Firm email |
| firm.client_email | Help email for clients |
| firm.website | Firm website |
| firm.logo_file_id | Firm logo |
| firm.time_zone | Time zone |
| firm.matter_number_format | Matter number format |
| security.totp_required.admin | Require two-factor for admins |
| security.totp_required.attorney | Require two-factor for attorneys |
| security.totp_required.staff | Require two-factor for staff |
| security.totp_required.accountant | Require two-factor for accountants |
| security.totp_required.client | Require two-factor for clients |
| security.password_optional | Sign in without a password |
| security.idle_timeout | Idle sign-out time |
| security.lockout_attempts | Failed sign-ins before lockout |
| security.lockout_length | Lockout length |
| security.api_rate_per_minute | API requests per minute |
| practice.case_number_patterns | Case number patterns |
| practice.conflict_score_minimum | Lowest conflict score shown |
| practice.party_roles | Party roles |
| practice.markers | Matter markers |
| billing.time_increment_minutes | Time increment |
| billing.timers_active_max | Timers per person |
| billing.default_hourly_rate_cents | Default hourly rate |
| billing.expense_markup_enabled | Mark up expenses |
| billing.expense_markup_percent | Expense markup |
| billing.expense_markup_show_on_invoice | Show expense markup on invoices |
| billing.payment_terms_days | Payment terms |
| billing.processor_authorization_lifetime | Payment authorization lifetime |
| billing.grace_period_days | Grace period |
| billing.late_interest_enabled | Charge late interest |
| billing.late_interest_annual_percent | Late interest rate |
| billing.invoice_number_format | Invoice number format |
| billing.default_client_message | Default invoice message |
| trust.evergreen_minimum_cents | Default evergreen minimum |
| trust.reconciliation_reminder_day | Reconciliation reminder day |
| trust.recon_match_days | Days apart for automatic matches |
| trust.recon_signoff_roles | Who can sign reconciliations |
| trust.recon_allow_unbalanced_signoff | Allow signing when it doesn't balance |
| trust.flag_email_extra | Extra trust flag recipients |
| calendar.deadline_reminder_days | Deadline reminders |
| calendar.event_reminder_days | Event reminder |
| calendar.ical_enabled | iCal feeds |
| calendar.available_dates_range_months | Available dates range |
| calendar.available_dates_purpose | Available dates purpose |
| calendar.available_dates_title | Available dates title |
| files.default_backend | Default storage |
| files.encrypt_local_disk | Encrypt local disk |
| files.encrypt_network | Encrypt network path |
| files.encrypt_s3 | Encrypt S3 storage |
| files.encrypt_dropbox | Encrypt Dropbox |
| files.backup_scope | Storage included in backups |
| files.max_upload_bytes | Largest upload |
| files.upload_chunk_bytes | Upload chunk size |
| files.default_folders | Default matter folders |
| files.drop_steady_seconds | Drop folder wait |
| files.publication_grant_minutes | Module file access window |
| editor.lawcraft_commit | LawCraft version |
| editor.lock_timeout | Edit lock timeout |
| editor.max_runs | Editor runs at once |
| editor.run_timeout | Editor run time limit |
| editor.run_memory_bytes | Editor run memory limit |
| editor.pdf_previews | PDF previews |
| doctender.enabled | Doc Tender on |
| doctender.naming_pattern | File naming pattern |
| doctender.review_confidence | Category model confidence |
| doctender.laya_url | Category model address |
| doctender.court_email_domains | Court email domains |
| doctender.photo_quiet | Photo grouping wait |
| doctender.retry_schedule | Retry schedule |
| doctender.review_recipients | Review queue recipients |
| doctender.daily_notice_time | Daily notice time |
| doctender.daily_notice_retry | Daily notice retry wait |
| doctender.daily_notice_overdue | Daily notice overdue after |
| doctender.lease_timeout | Worker lease length |
| doctender.max_attempts | Tries before the fallback model |
| doctender.edit_settle | Edit settle time |
| doctender.audio_max_gap | Largest transcript gap |
| doctender.audio_check_window | Transcript check window |
| doctender.video_segment | Video segment length |
| doctender.video_frame_interval | Video frame interval |
| doctender.provider_down_threshold | Provider outage threshold |
| home.max_saved_layouts | Saved layouts per user |
| search.min_chars | Search start |
| search.delay | Search delay |
| search.hits_all | Results per scope on all |
| search.hits_scope | Results in one scope |
| search.excerpt_chars | File excerpt length |
| activity.window_days | Activities feed window |
| activity.page_size | Activities feed page size |
| notes.page_size | Notes page size |
| mail.smtp_host | Mail server |
| mail.smtp_port | Mail server port |
| mail.smtp_timeout_seconds | Mail send time limit |
| mail.smtp_username | Mail username |
| mail.smtp_password | Mail password |
| mail.smtp_security | Mail encryption |
| mail.smtp_starttls | Require STARTTLS |
| mail.smtp_from | System mail from address |
| mail.route_through_email_module | Send through email module |
| mail.problem_recipients | Problem report recipients |
| notifications.defaults | Default notifications |
| appearance.preset | Color preset |
| appearance.heading_font | Heading font |
| appearance.body_font | Body font |
| appearance.text_size | Text size |
| appearance.staff_portal_label | Staff portal label |
| appearance.client_portal_label | Client portal label |
| appearance.mode | Color mode |
| appearance.colors | Custom colors |
| ai.timeout | AI wait before fallback |
| ai.primary_provider | Primary AI provider |
| ai.secondary_provider | Secondary AI provider |
| ai.primary_fast_model | Primary fast model |
| ai.primary_strong_model | Primary strong model |
| ai.secondary_fast_model | Secondary fast model |
| ai.secondary_strong_model | Secondary strong model |
| ai.openai_api_key | OpenAI API key |
| ai.anthropic_api_key | Anthropic API key |
| ai.compatible_api_key | Compatible endpoint API key |
| ai.local_api_key | Local endpoint API key |
| ai.compatible_base_url | Compatible endpoint URL |
| ai.local_base_url | Local model URL |
| ai.speech_to_text_model | Speech-to-text model |
| ai.labeling_model | Labeling model |
| ai.categorizing_model | Categorizing model |
| ai.model_prices | Model prices |
| ai.task_overrides | Per-task model overrides |
| modules.marketplace_address | Marketplace address |
| modules.alert_check | Module check frequency |
| modules.registry_host | Private registry address |
| modules.registry_username | Private registry username |
| modules.registry_password | Private registry password or token |
| modules.replace_time | Time and billing replacement module |
| modules.replace_trust | Trust replacement module |
| modules.replace_calendar | Calendar replacement module |
| updates.window_start | Update window start |
| updates.window_end | Update window end |
| updates.paused | Pause automatic updates |
| backups.nightly_time | Nightly backup time |
| backups.local_retention_days | Local backup retention |
| backups.test_restore_day | Test restore day |
| backups.log_retention_days | Log retention |
| backups.unfinished_upload_hours | Unfinished upload cleanup |
| backups.passphrase | Backup passphrase |
| backups.restore_warning_minutes | Restore warning |
| api.page_size | API page size |
| api.max_page_size | API maximum page size |
| api.idempotency_retention_hours | Idempotency key retention |
| api.bulk_batch_max | Bulk request limit |
| api.webhook_attempts | Webhook attempts |
| api.webhook_window_hours | Webhook retry window |
| llms.show_firm_name | Show firm name on llms.txt |
| llms.firm_paragraph | llms.txt firm paragraph |

## Batch 2 settings

These names extend the same catalog requirement without changing keys or defaults.

| Key | Label |
| --- | --- |
| `client_access.days_after_close` | Client access after closing |
| `client_access.invitation_note` | Note in the portal invitation |
| `practice.conflict_additional_names_max` | Additional names per conflict check |
| `practice.conflict_name_max_chars` | Conflict name length limit |
| `payments.processor_pending_grant_days` | Pending payment window |
| `billing.invoice_number_start` | Starting invoice number |
| `modules.inbound_webhook_max_bytes` | Incoming message size limit |
| `modules.inbound_webhook_rate_per_minute` | Incoming messages per minute |
| `modules.service_call_limit.createConflictRecord` | Add conflict records |
| `modules.service_call_limit.getCounty` | Read counties |
| `modules.service_call_limit.markFileStatus` | Change file status |
| `modules.service_call_limit.getNote` | Read a note |
| `modules.service_call_limit.listNote` | List notes |
| `modules.service_call_limit.listFile` | List files |
| `modules.service_call_limit.getDeadline` | Read a deadline |
| `modules.service_call_limit.listDeadline` | List deadlines |
| `modules.service_call_limit.getCalendarEvent` | Read a calendar event |
| `modules.service_call_limit.listMatterParty` | List matter parties |
| `modules.service_call_limit.getMatterParty` | Read a matter party |
| `modules.service_call_limit.getFirmProfile` | Read firm details |
| `modules.service_call_limit.listUserDirectory` | List staff |
| `modules.service_call_limit.listContactAddress` | List contact addresses |
| `modules.service_call_limit.getContactAddress` | Read a contact address |
| `modules.service_call_limit.createContactAddress` | Add contact addresses |
| `modules.service_call_limit.listPartyRole` | List party roles |
| `modules.service_call_limit.getPartyRole` | Read a party role |
| `modules.service_call_limit.listCustomFieldDefinition` | List custom fields |
| `modules.service_call_limit.getCustomFieldDefinition` | Read a custom field |
| `modules.service_call_limit.listSettings` | List settings |
| `modules.service_call_limit.getSetting` | Read a setting |
| `modules.service_call_limit.createContact` | Add contacts |
| `modules.service_call_limit.getContact` | Read a contact |
| `modules.service_call_limit.listContact` | List contacts |
| `modules.service_call_limit.createContactEmail` | Add contact emails |
| `modules.service_call_limit.updateContactEmail` | Change contact emails |
| `modules.service_call_limit.getContactEmail` | Read a contact email |
| `modules.service_call_limit.listContactEmail` | List contact emails |
| `modules.service_call_limit.createContactPhone` | Add contact phones |
| `modules.service_call_limit.updateContactPhone` | Change contact phones |
| `modules.service_call_limit.getContactPhone` | Read a contact phone |
| `modules.service_call_limit.listContactPhone` | List contact phones |
| `modules.service_call_limit.createMatter` | Add matters |
| `modules.service_call_limit.createMatterParty` | Add matter parties |
| `modules.service_call_limit.getMatter` | Read a matter |
| `modules.service_call_limit.listMatter` | List matters |
| `modules.service_call_limit.runConflictCheck` | Run conflict checks |
| `modules.service_call_limit.getConflictCheck` | Read a conflict check |
| `modules.service_call_limit.createCalendarEvent` | Add calendar events |
| `modules.service_call_limit.updateCalendarEvent` | Change calendar events |
| `modules.service_call_limit.deleteCalendarEvent` | Delete calendar events |
| `modules.service_call_limit.listCalendarEvent` | List calendar events |
| `modules.service_call_limit.previewAvailableDates` | Preview available dates |
| `modules.service_call_limit.createDeadline` | Add deadlines |
| `modules.service_call_limit.updateDeadline` | Change deadlines |
| `modules.service_call_limit.createNote` | Add notes |
| `modules.service_call_limit.listMatterTimeline` | Read matter timelines |
| `modules.service_call_limit.listFileRenditions` | List file copies |
| `modules.service_call_limit.downloadFileRendition` | Download file copies |
| `modules.public_page_rate_per_minute` | Public page requests per minute |
| `modules.public_page_max_bytes` | Public page request size limit |
| `modules.contract_call_max_bytes` | Request size between modules |
| `modules.tool_list_seconds` | Bot tool list wait |
| `modules.tool_call_limit` | Limit bot module calls |
| `modules.tool_call_seconds` | Bot call wait |
| `modules.staff_banner_order` | Staff banner order |

## Payments tab additions

| Key | Label |
| --- | --- |
| `payments.processor` | Payment processor |
| `lawpay.secret_key` | LawPay secret key |
| `lawpay.public_key` | Hosted fields public key |
| `lawpay.operating_account` | LawPay operating account |
| `lawpay.trust_account` | LawPay trust account |
| `lawpay.core_trust_account` | Togavsu trust account |
| `lawpay.api_url` | LawPay API address |
| `lawpay.hosted_fields_url` | LawPay hosted fields script |
| `lawpay.consult_fee_enabled` | Charge a consultation fee at intake |
| `lawpay.consult_fee_cents` | Consultation fee |
| `lawpay.emergency_fee_cents` | Emergency consultation fee |
| `lawpay.min_deposit_cents` | Minimum deposit |
| `lawpay.max_deposit_cents` | Maximum deposit |
| `lawpay.card_only` | Take cards only |
| `lawpay.pay_session_minutes` | Pay session length |
| `lawpay.webhook_token` | Webhook token |
| `lawpay.missed_charge_email_extra` | Extra missed-charge recipients |

## Payment plans and autopay group (Payments tab)

| Key | Label |
| --- | --- |
| `payments.plan_allow_operating` | Plans can pay operating |
| `payments.plan_allow_staff_enrollment` | Staff can enroll by phone |
| `payments.plan_authorization_text` | Plan authorization text |
| `payments.plan_poll_minutes` | Plan check interval |
| `payments.plan_failure_notify` | Who hears about failed installments |
| `payments.autopay_enabled` | Offer invoice autopay |
| `payments.autopay_default_cap_cents` | Default autopay limit |
| `payments.autopay_authorization_text` | Autopay authorization text |
| `payments.autopay_apply_to_invoice` | Apply autopay to the invoice |
