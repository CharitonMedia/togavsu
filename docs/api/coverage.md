# API and MCP coverage

Generated from `api/openapi/v1/openapi.json`. Each row is one operation and its MCP tool, roles, and scopes.
docs/api/conventions.md describes where the running core differs from the OpenAPI document.

| Feature | Method | Path | Operation | MCP | Roles | Scopes |
| --- | --- | --- | --- | --- | --- | --- |
| openapi | `GET` | `/api/v1/openapi.json` | `getOpenAPI` | required:getOpenAPI | public | none |
| llms | `GET` | `/llms.txt` | `getLlmsTxt` | required:getLlmsTxt | public | none |
| llms | `GET` | `/api/v1/llms.txt` | `getLlmsTxtV1` | alias:getLlmsTxt | public | none |
| health | `GET` | `/healthz` | `getHealthz` | required:getHealthz | public | none |
| health | `GET` | `/api/v1/health` | `getHealth` | alias:getHealthz | public | none |
| mcp | `POST` | `/mcp` | `postMcp` | transport:transport | admin, attorney, staff, accountant, client | none |
| setup | `GET` | `/api/v1/setup` | `getSetup` | required:getSetup | public | none |
| setup | `POST` | `/api/v1/setup` | `createSetup` | required:createSetup | public | none |
| auth | `POST` | `/api/v1/auth/login` | `login` | required:login | public | none |
| auth | `POST` | `/api/v1/auth/totp` | `verifyTotp` | required:verifyTotp | public | none |
| auth, setup | `POST` | `/api/v1/auth/totp/enroll` | `startTotpEnrollment` | required:startTotpEnrollment | public | none |
| auth, setup | `POST` | `/api/v1/auth/totp/confirm` | `confirmTotpEnrollment` | required:confirmTotpEnrollment | public | none |
| auth | `POST` | `/api/v1/auth/recovery` | `verifyRecoveryCode` | required:verifyRecoveryCode | public | none |
| auth | `POST` | `/api/v1/auth/logout` | `logout` | required:logout | admin, attorney, staff, accountant, client | sessions:write |
| auth | `POST` | `/api/v1/auth/password-resets` | `requestPasswordReset` | required:requestPasswordReset | public | none |
| auth | `POST` | `/api/v1/auth/password-resets/confirm` | `confirmPasswordReset` | required:confirmPasswordReset | public | none |
| profile | `GET` | `/api/v1/me` | `getMe` | required:getMe | admin, attorney, staff, accountant, client | profile:read |
| profile | `PATCH` | `/api/v1/me` | `updateMe` | required:updateMe | admin, attorney, staff, accountant, client | profile:write |
| calendar | `GET` | `/api/v1/me/appointments` | `listMeAppointments` | required:listMeAppointments | client | calendar:read |
| trust-replenishment | `GET` | `/api/v1/me/trust` | `getMeTrust` | required:getMeTrust | client | trust:read |
| trust-ledger | `GET` | `/api/v1/me/trust-ledger` | `getMeTrustLedger` | required:getMeTrustLedger | client | trust:read |
| profile | `GET` | `/api/v1/me/contact` | `getMeContact` | required:getMeContact | client | profile:read |
| profile | `PATCH` | `/api/v1/me/contact` | `updateMeContact` | required:updateMeContact | client | profile:write |
| profile | `POST` | `/api/v1/me/email-change` | `requestEmailChange` | required:requestEmailChange | admin, attorney, staff, accountant, client | profile:write |
| profile | `POST` | `/api/v1/me/email-change/confirm` | `confirmEmailChange` | required:confirmEmailChange | admin, attorney, staff, accountant, client | profile:write |
| profile | `POST` | `/api/v1/me/password` | `changePassword` | required:changePassword | admin, attorney, staff, accountant, client | profile:write |
| auth | `POST` | `/api/v1/me/totp/reset` | `resetTotp` | required:resetTotp | admin, attorney, staff, accountant, client | profile:write |
| auth | `POST` | `/api/v1/me/totp/reset/confirm` | `confirmTotpReset` | required:confirmTotpReset | admin, attorney, staff, accountant, client | profile:write |
| auth | `POST` | `/api/v1/me/recovery-codes` | `regenerateRecoveryCodes` | required:regenerateRecoveryCodes | admin, attorney, staff, accountant, client | profile:write |
| me-settings | `GET` | `/api/v1/me/settings` | `getMeSettings` | required:getMeSettings | admin, attorney, staff, accountant, client | profile:read |
| me-settings | `PATCH` | `/api/v1/me/settings` | `updateMeSettings` | required:updateMeSettings | admin, attorney, staff, accountant, client | profile:write |
| notification-preferences | `GET` | `/api/v1/me/notification-preferences` | `getNotificationPreferences` | required:getNotificationPreferences | admin, attorney, staff, accountant | notifications:read |
| notification-preferences | `PUT` | `/api/v1/me/notification-preferences` | `putNotificationPreferences` | required:putNotificationPreferences | admin, attorney, staff, accountant | notifications:write |
| sidebar | `GET` | `/api/v1/me/sidebar` | `getSidebarState` | required:getSidebarState | admin, attorney, staff, accountant | profile:read |
| sidebar | `PUT` | `/api/v1/me/sidebar` | `putSidebarState` | required:putSidebarState | admin, attorney, staff, accountant | profile:write |
| auth | `GET` | `/api/v1/sessions` | `listSessions` | required:listSessions | admin, attorney, staff, accountant, client | sessions:read |
| auth | `DELETE` | `/api/v1/sessions/{session_id}` | `deleteSession` | required:deleteSession | admin, attorney, staff, accountant, client | sessions:write |
| users | `GET` | `/api/v1/users` | `listUser` | required:listUser | admin | users:read |
| users | `POST` | `/api/v1/users` | `createUser` | required:createUser | admin | users:write |
| users | `GET` | `/api/v1/users/{user_id}` | `getUser` | required:getUser | admin | users:read |
| users | `PATCH` | `/api/v1/users/{user_id}` | `updateUser` | required:updateUser | admin | users:write |
| users | `POST` | `/api/v1/users/{user_id}/deactivate` | `deactivateUser` | required:deactivateUser | admin | users:write |
| users | `POST` | `/api/v1/users/{user_id}/reactivate` | `reactivateUser` | required:reactivateUser | admin | users:write |
| firm-profile | `GET` | `/api/v1/firm-profile` | `getFirmProfile` | required:getFirmProfile | admin, attorney, staff, accountant, client | firm:read |
| books | `GET` | `/api/v1/books/profile` | `getBooksProfile` | required:getBooksProfile | admin, attorney, staff, accountant | books:read |
| books | `GET` | `/api/v1/books/matters/{matter_id}` | `getBooksMatter` | required:getBooksMatter | admin, attorney, staff, accountant | books:read |
| books | `GET` | `/api/v1/books/contacts/{contact_id}` | `getBooksContact` | required:getBooksContact | admin, attorney, staff, accountant | books:read |
| modules | `GET` | `/api/v1/modules/contact-phone-items` | `listContactPhoneItems` | required:listContactPhoneItems | admin, attorney, staff | contacts:read |
| user-directory | `GET` | `/api/v1/user-directory` | `listUserDirectory` | required:listUserDirectory | admin, attorney, staff, client | users:directory |
| client-access | `GET` | `/api/v1/client-access` | `getClientAccess` | required:getClientAccess | admin, attorney, staff | client_access:read |
| client-access | `POST` | `/api/v1/client-access` | `grantClientAccess` | required:grantClientAccess | admin, attorney, staff | client_access:write |
| client-access | `POST` | `/api/v1/client-access/{user_id}/temporary-password` | `resetClientAccessPassword` | required:resetClientAccessPassword | admin, attorney, staff | client_access:write |
| client-access | `POST` | `/api/v1/client-access/{user_id}/deactivate` | `deactivateClientAccess` | required:deactivateClientAccess | admin, attorney, staff | client_access:write |
| client-access | `POST` | `/api/v1/client-access/{user_id}/reactivate` | `reactivateClientAccess` | required:reactivateClientAccess | admin, attorney, staff | client_access:write |
| api-tokens, profile | `GET` | `/api/v1/api-tokens` | `listApiToken` | required:listApiToken | admin, attorney, staff, accountant, client | tokens:read |
| api-tokens | `POST` | `/api/v1/api-tokens` | `createApiToken` | required:createApiToken | admin | tokens:write |
| api-tokens, profile | `GET` | `/api/v1/api-tokens/{token_id}` | `getApiToken` | required:getApiToken | admin, attorney, staff, accountant, client | tokens:read |
| api-tokens | `DELETE` | `/api/v1/api-tokens/{token_id}` | `revokeApiToken` | required:revokeApiToken | admin, attorney, staff, accountant, client | tokens:write |
| contacts | `GET` | `/api/v1/contacts` | `listContact` | required:listContact | admin, attorney, staff | contacts:read |
| contacts | `POST` | `/api/v1/contacts` | `createContact` | required:createContact | admin, attorney, staff | contacts:write |
| contacts | `GET` | `/api/v1/contacts/{contact_id}` | `getContact` | required:getContact | admin, attorney, staff | contacts:read |
| contacts | `PATCH` | `/api/v1/contacts/{contact_id}` | `updateContact` | required:updateContact | admin, attorney, staff | contacts:write |
| contacts | `POST` | `/api/v1/contacts/{contact_id}/archive` | `archiveContact` | required:archiveContact | admin, attorney, staff | contacts:write |
| contacts, edit-history | `GET` | `/api/v1/contacts/{contact_id}/history` | `historyContact` | required:historyContact | admin, attorney, staff | contacts:read |
| contacts, bulk | `POST` | `/api/v1/contacts:bulk` | `bulkContact` | required:bulkContact | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-addresses` | `listContactAddress` | required:listContactAddress | admin, attorney, staff | contacts:read |
| contact-channels | `POST` | `/api/v1/contact-addresses` | `createContactAddress` | required:createContactAddress | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-addresses/{address_id}` | `getContactAddress` | required:getContactAddress | admin, attorney, staff | contacts:read |
| contact-channels | `PATCH` | `/api/v1/contact-addresses/{address_id}` | `updateContactAddress` | required:updateContactAddress | admin, attorney, staff | contacts:write |
| contact-channels, bulk | `POST` | `/api/v1/contact-addresses:bulk` | `bulkContactAddress` | required:bulkContactAddress | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-emails` | `listContactEmail` | required:listContactEmail | admin, attorney, staff | contacts:read |
| contact-channels | `POST` | `/api/v1/contact-emails` | `createContactEmail` | required:createContactEmail | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-emails/{email_id}` | `getContactEmail` | required:getContactEmail | admin, attorney, staff | contacts:read |
| contact-channels | `PATCH` | `/api/v1/contact-emails/{email_id}` | `updateContactEmail` | required:updateContactEmail | admin, attorney, staff | contacts:write |
| contact-channels, bulk | `POST` | `/api/v1/contact-emails:bulk` | `bulkContactEmail` | required:bulkContactEmail | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-phones` | `listContactPhone` | required:listContactPhone | admin, attorney, staff | contacts:read |
| contact-channels | `POST` | `/api/v1/contact-phones` | `createContactPhone` | required:createContactPhone | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-phones/{phone_id}` | `getContactPhone` | required:getContactPhone | admin, attorney, staff | contacts:read |
| contact-channels | `PATCH` | `/api/v1/contact-phones/{phone_id}` | `updateContactPhone` | required:updateContactPhone | admin, attorney, staff | contacts:write |
| contact-channels, bulk | `POST` | `/api/v1/contact-phones:bulk` | `bulkContactPhone` | required:bulkContactPhone | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-tags` | `listContactTag` | required:listContactTag | admin, attorney, staff | contacts:read |
| contact-channels | `POST` | `/api/v1/contact-tags` | `createContactTag` | required:createContactTag | admin, attorney, staff | contacts:write |
| contact-channels | `GET` | `/api/v1/contact-tags/{tag_id}` | `getContactTag` | required:getContactTag | admin, attorney, staff | contacts:read |
| contact-channels | `PATCH` | `/api/v1/contact-tags/{tag_id}` | `updateContactTag` | required:updateContactTag | admin, attorney, staff | contacts:write |
| contact-channels, bulk | `POST` | `/api/v1/contact-tags:bulk` | `bulkContactTag` | required:bulkContactTag | admin, attorney, staff | contacts:write |
| contacts | `POST` | `/api/v1/contacts/capture` | `captureContact` | required:captureContact | admin, attorney, staff | contacts:read, contacts:write |
| contacts, contact-channels | `GET` | `/api/v1/contacts/lookup-phone` | `lookupContactPhone` | required:lookupContactPhone | admin, attorney, staff | contacts:read |
| contacts, merge | `POST` | `/api/v1/contacts/{contact_id}/merge` | `mergeContact` | required:mergeContact | admin, attorney, staff | contacts:write |
| matters, matter-glance, include-extensions | `GET` | `/api/v1/matters` | `listMatter` | required:listMatter | admin, attorney, staff, client | matters:read |
| matters, matter-glance, include-extensions | `POST` | `/api/v1/matters` | `createMatter` | required:createMatter | admin, attorney, staff | matters:write |
| matters, matter-glance, include-extensions | `GET` | `/api/v1/matters/{matter_id}` | `getMatter` | required:getMatter | admin, attorney, staff, client | matters:read |
| matters, matter-glance, include-extensions | `PATCH` | `/api/v1/matters/{matter_id}` | `updateMatter` | required:updateMatter | admin, attorney, staff | matters:write |
| matters, matter-glance, include-extensions | `POST` | `/api/v1/matters/{matter_id}/archive` | `archiveMatter` | required:archiveMatter | admin, attorney, staff | matters:write |
| matters, matter-glance, include-extensions, edit-history | `GET` | `/api/v1/matters/{matter_id}/history` | `historyMatter` | required:historyMatter | admin, attorney, staff, client | matters:read |
| matters, matter-glance, include-extensions, bulk | `POST` | `/api/v1/matters:bulk` | `bulkMatter` | required:bulkMatter | admin, attorney, staff | matters:write |
| matters | `GET` | `/api/v1/matters/lookup` | `lookupMatters` | required:lookupMatters | admin, attorney, staff | matters:read |
| matter-close | `GET` | `/api/v1/matters/{matter_id}/close-preview` | `previewMatterClose` | required:previewMatterClose | admin, attorney, staff | matters:read |
| matter-close | `POST` | `/api/v1/matters/{matter_id}/close` | `closeMatter` | required:closeMatter | admin, attorney, staff | matters:write |
| matter-reopen | `POST` | `/api/v1/matters/{matter_id}/reopen` | `reopenMatter` | required:reopenMatter | admin, attorney, staff | matters:write |
| matters, merge | `POST` | `/api/v1/matters/{matter_id}/merge` | `mergeMatter` | required:mergeMatter | admin, attorney, staff | matters:write |
| missing-case-number | `GET` | `/api/v1/worklists/matters-missing-case-number` | `listMattersMissingCaseNumber` | required:listMattersMissingCaseNumber | admin, attorney, staff | matters:read |
| activity | `GET` | `/api/v1/matters/{matter_id}/timeline` | `listMatterTimeline` | required:listMatterTimeline | admin, attorney, staff | events:read |
| matter-parties | `GET` | `/api/v1/matter-parties` | `listMatterParty` | required:listMatterParty | admin, attorney, staff | matters:read |
| matter-parties | `POST` | `/api/v1/matter-parties` | `createMatterParty` | required:createMatterParty | admin, attorney, staff | matters:write |
| matter-parties | `GET` | `/api/v1/matter-parties/{party_id}` | `getMatterParty` | required:getMatterParty | admin, attorney, staff | matters:read |
| matter-parties | `PATCH` | `/api/v1/matter-parties/{party_id}` | `updateMatterParty` | required:updateMatterParty | admin, attorney, staff | matters:write |
| matter-parties | `DELETE` | `/api/v1/matter-parties/{party_id}` | `deleteMatterParty` | required:deleteMatterParty | admin, attorney, staff | matters:write |
| matter-parties, bulk | `POST` | `/api/v1/matter-parties:bulk` | `bulkMatterParty` | required:bulkMatterParty | admin, attorney, staff | matters:write |
| matter-markers | `GET` | `/api/v1/matter-markers` | `listMatterMarker` | required:listMatterMarker | admin, attorney, staff | matters:read |
| matter-markers | `POST` | `/api/v1/matter-markers` | `createMatterMarker` | required:createMatterMarker | admin, attorney, staff | matters:write |
| matter-markers | `GET` | `/api/v1/matter-markers/{matter_marker_id}` | `getMatterMarker` | required:getMatterMarker | admin, attorney, staff | matters:read |
| matter-markers | `PATCH` | `/api/v1/matter-markers/{matter_marker_id}` | `updateMatterMarker` | required:updateMatterMarker | admin, attorney, staff | matters:write |
| matter-markers | `DELETE` | `/api/v1/matter-markers/{matter_marker_id}` | `deleteMatterMarker` | required:deleteMatterMarker | admin, attorney, staff | matters:write |
| matter-markers, bulk | `POST` | `/api/v1/matter-markers:bulk` | `bulkMatterMarker` | required:bulkMatterMarker | admin, attorney, staff | matters:write |
| matter-markers | `GET` | `/api/v1/marker-definitions` | `listMarkerDefinition` | required:listMarkerDefinition | admin, attorney, staff | settings:read |
| matter-markers | `POST` | `/api/v1/marker-definitions` | `createMarkerDefinition` | required:createMarkerDefinition | admin | settings:write |
| matter-markers | `GET` | `/api/v1/marker-definitions/{marker_id}` | `getMarkerDefinition` | required:getMarkerDefinition | admin, attorney, staff | settings:read |
| matter-markers | `PATCH` | `/api/v1/marker-definitions/{marker_id}` | `updateMarkerDefinition` | required:updateMarkerDefinition | admin | settings:write |
| matter-markers | `POST` | `/api/v1/modules/{module_id}/markers` | `createModuleMarker` | required:createModuleMarker | public | markers:write |
| matter-markers | `PATCH` | `/api/v1/modules/{module_id}/markers/{marker_id}` | `updateModuleMarker` | required:updateModuleMarker | public | markers:write |
| matter-markers | `POST` | `/api/v1/modules/{module_id}/markers/{marker_id}/revoke` | `revokeModuleMarker` | required:revokeModuleMarker | public | markers:write |
| fee-agreements | `GET` | `/api/v1/fee-agreements` | `listFeeAgreement` | required:listFeeAgreement | admin, attorney, staff | matters:read |
| fee-agreements | `POST` | `/api/v1/fee-agreements` | `createFeeAgreement` | required:createFeeAgreement | admin, attorney, staff | matters:write |
| fee-agreements | `GET` | `/api/v1/fee-agreements/{fee_agreement_id}` | `getFeeAgreement` | required:getFeeAgreement | admin, attorney, staff | matters:read |
| fee-agreements | `PATCH` | `/api/v1/fee-agreements/{fee_agreement_id}` | `updateFeeAgreement` | required:updateFeeAgreement | admin, attorney, staff | matters:write |
| fee-agreements, edit-history | `GET` | `/api/v1/fee-agreements/{fee_agreement_id}/history` | `historyFeeAgreement` | required:historyFeeAgreement | admin, attorney, staff | matters:read |
| fee-agreements, bulk | `POST` | `/api/v1/fee-agreements:bulk` | `bulkFeeAgreement` | required:bulkFeeAgreement | admin, attorney, staff | matters:write |
| notes | `GET` | `/api/v1/notes` | `listNote` | required:listNote | admin, attorney, staff | notes:read |
| notes | `POST` | `/api/v1/notes` | `createNote` | required:createNote | admin, attorney, staff | notes:write |
| notes | `GET` | `/api/v1/notes/{note_id}` | `getNote` | required:getNote | admin, attorney, staff | notes:read |
| notes | `PATCH` | `/api/v1/notes/{note_id}` | `updateNote` | required:updateNote | admin, attorney, staff | notes:write |
| notes | `POST` | `/api/v1/notes/{note_id}/archive` | `archiveNote` | required:archiveNote | admin, attorney, staff | notes:write |
| notes, bulk | `POST` | `/api/v1/notes:bulk` | `bulkNote` | required:bulkNote | admin, attorney, staff | notes:write |
| conflicts | `GET` | `/api/v1/conflict-records` | `listConflictRecord` | required:listConflictRecord | admin, attorney, staff | conflicts:read |
| conflicts | `POST` | `/api/v1/conflict-records` | `createConflictRecord` | required:createConflictRecord | admin, attorney, staff | conflicts:write |
| conflicts | `GET` | `/api/v1/conflict-records/{conflict_record_id}` | `getConflictRecord` | required:getConflictRecord | admin, attorney, staff | conflicts:read |
| conflicts | `PATCH` | `/api/v1/conflict-records/{conflict_record_id}` | `updateConflictRecord` | required:updateConflictRecord | admin, attorney, staff | conflicts:write |
| conflicts, bulk | `POST` | `/api/v1/conflict-records:bulk` | `bulkConflictRecord` | required:bulkConflictRecord | admin, attorney, staff | conflicts:write |
| conflicts | `POST` | `/api/v1/matters/{matter_id}/conflict-checks` | `runConflictCheck` | required:runConflictCheck | admin, attorney, staff | conflicts:read |
| conflicts | `GET` | `/api/v1/conflict-checks` | `listConflictChecks` | required:listConflictChecks | admin, attorney, staff | conflicts:read |
| conflicts | `GET` | `/api/v1/conflict-checks/{conflict_check_id}` | `getConflictCheck` | required:getConflictCheck | admin, attorney, staff | conflicts:read |
| conflicts | `POST` | `/api/v1/conflict-checks/{conflict_check_id}/decisions` | `decideConflictHit` | required:decideConflictHit | admin, attorney, staff | conflicts:decide |
| practice-areas | `GET` | `/api/v1/practice-areas` | `listPracticeArea` | required:listPracticeArea | admin, attorney, staff | settings:read |
| practice-areas | `POST` | `/api/v1/practice-areas` | `createPracticeArea` | required:createPracticeArea | admin | settings:write |
| practice-areas | `GET` | `/api/v1/practice-areas/{practice_area_id}` | `getPracticeArea` | required:getPracticeArea | admin, attorney, staff | settings:read |
| practice-areas | `PATCH` | `/api/v1/practice-areas/{practice_area_id}` | `updatePracticeArea` | required:updatePracticeArea | admin | settings:write |
| counties | `GET` | `/api/v1/counties` | `listCounty` | required:listCounty | admin, attorney, staff | settings:read |
| counties | `POST` | `/api/v1/counties` | `createCounty` | required:createCounty | admin | settings:write |
| counties | `GET` | `/api/v1/counties/{county_id}` | `getCounty` | required:getCounty | admin, attorney, staff | settings:read |
| counties | `PATCH` | `/api/v1/counties/{county_id}` | `updateCounty` | required:updateCounty | admin | settings:write |
| referral-sources | `GET` | `/api/v1/referral-sources` | `listReferralSource` | required:listReferralSource | admin, attorney, staff | settings:read |
| referral-sources | `POST` | `/api/v1/referral-sources` | `createReferralSource` | required:createReferralSource | admin | settings:write |
| referral-sources | `GET` | `/api/v1/referral-sources/{referral_source_id}` | `getReferralSource` | required:getReferralSource | admin, attorney, staff | settings:read |
| referral-sources | `PATCH` | `/api/v1/referral-sources/{referral_source_id}` | `updateReferralSource` | required:updateReferralSource | admin | settings:write |
| party-roles | `GET` | `/api/v1/party-roles` | `listPartyRole` | required:listPartyRole | admin, attorney, staff | settings:read |
| party-roles | `POST` | `/api/v1/party-roles` | `createPartyRole` | required:createPartyRole | admin | settings:write |
| party-roles | `GET` | `/api/v1/party-roles/{party_role_id}` | `getPartyRole` | required:getPartyRole | admin, attorney, staff | settings:read |
| party-roles | `PATCH` | `/api/v1/party-roles/{party_role_id}` | `updatePartyRole` | required:updatePartyRole | admin | settings:write |
| fee-items | `GET` | `/api/v1/fee-items` | `listFeeItem` | required:listFeeItem | admin, attorney, staff | settings:read |
| fee-items | `POST` | `/api/v1/fee-items` | `createFeeItem` | required:createFeeItem | admin | settings:write |
| fee-items | `GET` | `/api/v1/fee-items/{fee_item_id}` | `getFeeItem` | required:getFeeItem | admin, attorney, staff | settings:read |
| fee-items | `PATCH` | `/api/v1/fee-items/{fee_item_id}` | `updateFeeItem` | required:updateFeeItem | admin | settings:write |
| activity-types | `GET` | `/api/v1/activity-types` | `listActivityType` | required:listActivityType | admin, attorney, staff | settings:read |
| activity-types | `POST` | `/api/v1/activity-types` | `createActivityType` | required:createActivityType | admin | settings:write |
| activity-types | `GET` | `/api/v1/activity-types/{activity_type_id}` | `getActivityType` | required:getActivityType | admin, attorney, staff | settings:read |
| activity-types | `PATCH` | `/api/v1/activity-types/{activity_type_id}` | `updateActivityType` | required:updateActivityType | admin | settings:write |
| activity-types | `DELETE` | `/api/v1/activity-types/{activity_type_id}` | `deleteActivityType` | required:deleteActivityType | admin | settings:write |
| expense-types | `GET` | `/api/v1/expense-types` | `listExpenseType` | required:listExpenseType | admin, attorney, staff | settings:read |
| expense-types | `POST` | `/api/v1/expense-types` | `createExpenseType` | required:createExpenseType | admin | settings:write |
| expense-types | `GET` | `/api/v1/expense-types/{expense_type_id}` | `getExpenseType` | required:getExpenseType | admin, attorney, staff | settings:read |
| expense-types | `PATCH` | `/api/v1/expense-types/{expense_type_id}` | `updateExpenseType` | required:updateExpenseType | admin | settings:write |
| expense-types | `DELETE` | `/api/v1/expense-types/{expense_type_id}` | `deleteExpenseType` | required:deleteExpenseType | admin | settings:write |
| custom-fields | `GET` | `/api/v1/custom-field-definitions` | `listCustomFieldDefinition` | required:listCustomFieldDefinition | admin, attorney, staff | settings:read |
| custom-fields | `POST` | `/api/v1/custom-field-definitions` | `createCustomFieldDefinition` | required:createCustomFieldDefinition | admin | settings:write |
| custom-fields | `GET` | `/api/v1/custom-field-definitions/{definition_id}` | `getCustomFieldDefinition` | required:getCustomFieldDefinition | admin, attorney, staff | settings:read |
| custom-fields | `PATCH` | `/api/v1/custom-field-definitions/{definition_id}` | `updateCustomFieldDefinition` | required:updateCustomFieldDefinition | admin | settings:write |
| custom-fields | `POST` | `/api/v1/custom-field-definitions/{definition_id}/retire` | `retireCustomFieldDefinition` | required:retireCustomFieldDefinition | admin | settings:write |
| custom-fields | `PUT` | `/api/v1/matters/{matter_id}/custom-fields` | `putMatterCustomFields` | required:putMatterCustomFields | admin, attorney, staff | matters:write |
| custom-fields | `PUT` | `/api/v1/time-entries/{time_entry_id}/custom-fields` | `putTimeEntryCustomFields` | required:putTimeEntryCustomFields | admin, attorney, staff | time:write |
| custom-fields | `PUT` | `/api/v1/expenses/{expense_id}/custom-fields` | `putExpenseCustomFields` | required:putExpenseCustomFields | admin, attorney, staff | expenses:write |
| custom-fields, bulk | `POST` | `/api/v1/custom-field-values:bulk` | `bulkCustomFieldValue` | required:bulkCustomFieldValue | admin, attorney, staff | contacts:write, matters:write, time:write, expenses:write |
| custom-fields | `PUT` | `/api/v1/contacts/{contact_id}/custom-fields` | `putContactCustomFields` | required:putContactCustomFields | admin, attorney, staff | contacts:write |
| time-entries | `GET` | `/api/v1/time-entries` | `listTimeEntry` | required:listTimeEntry | admin, attorney, staff, accountant | time:read |
| time-entries | `POST` | `/api/v1/time-entries` | `createTimeEntry` | required:createTimeEntry | admin, attorney, staff | time:write |
| time-entries | `GET` | `/api/v1/time-entries/{time_entry_id}` | `getTimeEntry` | required:getTimeEntry | admin, attorney, staff, accountant | time:read |
| time-entries | `PATCH` | `/api/v1/time-entries/{time_entry_id}` | `updateTimeEntry` | required:updateTimeEntry | admin, attorney, staff | time:write |
| time-entries | `DELETE` | `/api/v1/time-entries/{time_entry_id}` | `deleteTimeEntry` | required:deleteTimeEntry | admin, attorney, staff | time:write |
| time-entries, edit-history | `GET` | `/api/v1/time-entries/{time_entry_id}/history` | `historyTimeEntry` | required:historyTimeEntry | admin, attorney, staff, accountant | time:read |
| time-entries, bulk | `POST` | `/api/v1/time-entries:bulk` | `bulkTimeEntry` | required:bulkTimeEntry | admin, attorney, staff | time:write |
| timers | `GET` | `/api/v1/timers` | `listTimer` | required:listTimer | admin, attorney, staff | time:read |
| timers | `POST` | `/api/v1/timers` | `createTimer` | required:createTimer | admin, attorney, staff | time:write |
| timers | `GET` | `/api/v1/timers/{timer_id}` | `getTimer` | required:getTimer | admin, attorney, staff | time:read |
| timers | `PATCH` | `/api/v1/timers/{timer_id}` | `updateTimer` | required:updateTimer | admin, attorney, staff | time:write |
| timers | `DELETE` | `/api/v1/timers/{timer_id}` | `deleteTimer` | required:deleteTimer | admin, attorney, staff | time:write |
| timers | `POST` | `/api/v1/timers/{timer_id}/reset` | `resetTimer` | required:resetTimer | admin, attorney, staff | time:write |
| timers | `POST` | `/api/v1/timers/{timer_id}/save` | `saveTimer` | required:saveTimer | admin, attorney, staff | time:write |
| timers | `POST` | `/api/v1/timers/{timer_id}/pause` | `pauseTimer` | required:pauseTimer | admin, attorney, staff | time:write |
| timers | `POST` | `/api/v1/timers/{timer_id}/stop` | `stopTimer` | required:stopTimer | admin, attorney, staff | time:write |
| timers | `POST` | `/api/v1/timers/{timer_id}/resume` | `resumeTimer` | required:resumeTimer | admin, attorney, staff | time:write |
| expenses | `GET` | `/api/v1/expenses` | `listExpense` | required:listExpense | admin, attorney, staff, accountant | expenses:read |
| expenses | `POST` | `/api/v1/expenses` | `createExpense` | required:createExpense | admin, attorney, staff | expenses:write |
| expenses | `GET` | `/api/v1/expenses/{expense_id}` | `getExpense` | required:getExpense | admin, attorney, staff, accountant | expenses:read |
| expenses | `PATCH` | `/api/v1/expenses/{expense_id}` | `updateExpense` | required:updateExpense | admin, attorney, staff | expenses:write |
| expenses, edit-history | `GET` | `/api/v1/expenses/{expense_id}/history` | `historyExpense` | required:historyExpense | admin, attorney, staff, accountant | expenses:read |
| expenses, bulk | `POST` | `/api/v1/expenses:bulk` | `bulkExpense` | required:bulkExpense | admin, attorney, staff | expenses:write |
| invoices | `GET` | `/api/v1/invoices` | `listInvoice` | required:listInvoice | admin, attorney, staff, accountant, client | invoices:read |
| invoices | `GET` | `/api/v1/invoices/{invoice_id}` | `getInvoice` | required:getInvoice | admin, attorney, staff, accountant, client | invoices:read |
| invoices | `PATCH` | `/api/v1/invoices/{invoice_id}` | `updateInvoice` | required:updateInvoice | admin, attorney, staff | invoices:write |
| invoices, edit-history | `GET` | `/api/v1/invoices/{invoice_id}/history` | `historyInvoice` | required:historyInvoice | admin, attorney, staff, accountant, client | invoices:read |
| invoices, billing-worklist | `POST` | `/api/v1/invoice-drafts` | `createInvoiceDrafts` | required:createInvoiceDrafts | admin, attorney, staff | invoices:write |
| invoices, bulk | `POST` | `/api/v1/invoices:bulk` | `bulkInvoice` | required:bulkInvoice | admin, attorney, staff | invoices:write |
| invoices | `PUT` | `/api/v1/invoices/{invoice_id}/draft` | `updateInvoiceDraft` | required:updateInvoiceDraft | admin, attorney, staff | invoices:write |
| invoices | `POST` | `/api/v1/invoices/{invoice_id}/approve` | `approveInvoice` | required:approveInvoice | admin, attorney, staff | invoices:approve |
| invoices | `POST` | `/api/v1/invoices/{invoice_id}/send` | `sendInvoice` | required:sendInvoice | admin, attorney, staff | invoices:send |
| invoices | `GET` | `/api/v1/invoices/{invoice_id}/pdf` | `getInvoicePdf` | required:getInvoicePdf | admin, attorney, staff, accountant, client | invoices:read |
| invoices | `POST` | `/api/v1/invoices/{invoice_id}/void` | `voidInvoice` | required:voidInvoice | admin, attorney, staff | invoices:write |
| collections, trust-ledger | `GET` | `/api/v1/invoices/{invoice_id}/apply-trust` | `getInvoiceApplyTrust` | required:getInvoiceApplyTrust | admin, attorney, staff, accountant | invoices:read |
| collections, trust-ledger | `POST` | `/api/v1/invoices/{invoice_id}/apply-trust` | `applyTrustToInvoice` | required:applyTrustToInvoice | admin, attorney, staff | trust:withdraw |
| invoices, collections | `POST` | `/api/v1/invoices/{invoice_id}/write-off` | `writeOffInvoice` | required:writeOffInvoice | admin, attorney, staff | invoices:write |
| collections, trust-replenishment | `POST` | `/api/v1/invoices/{invoice_id}/replenishment-requests` | `requestInvoiceReplenishment` | required:requestInvoiceReplenishment | admin, attorney, staff | trust:write |
| payments, collections | `GET` | `/api/v1/payments` | `listPayment` | required:listPayment | admin, attorney, staff, accountant | payments:read |
| payments, collections | `POST` | `/api/v1/payments` | `createPayment` | required:createPayment | admin, attorney, staff | payments:write |
| payments, collections | `GET` | `/api/v1/payments/{payment_id}` | `getPayment` | required:getPayment | admin, attorney, staff, accountant | payments:read |
| payments, collections, bulk | `POST` | `/api/v1/payments:bulk` | `bulkPayment` | required:bulkPayment | admin, attorney, staff | payments:write |
| payments | `POST` | `/api/v1/payments/processor-initializations` | `initiateProcessorPayment` | required:initiateProcessorPayment | admin, attorney, staff, client | payments:write |
| payments | `POST` | `/api/v1/payments/{payment_id}/status` | `updatePaymentStatus` | required:updatePaymentStatus | admin, attorney, staff | payments:write |
| payments | `POST` | `/api/v1/payments/{payment_id}/reverse` | `reversePayment` | required:reversePayment | admin, attorney, staff | payments:write |
| payments | `GET` | `/api/v1/payments/{payment_id}/refunds` | `listPaymentRefunds` | required:listPaymentRefunds | admin, attorney, staff, accountant | payments:read |
| payments | `POST` | `/api/v1/payments/{payment_id}/refunds` | `createPaymentRefund` | required:createPaymentRefund | admin, attorney, staff | payments:write |
| payments | `POST` | `/api/v1/payments/{payment_id}/check-refund` | `checkLawPayRefund` | required:checkLawPayRefund | admin, attorney, staff | payments:write |
| payments | `POST` | `/api/v1/payments/{payment_id}/refunds/{refund_id}/status` | `updatePaymentRefundStatus` | required:updatePaymentRefundStatus | admin, attorney, staff | payments:write |
| billing-worklist | `GET` | `/api/v1/billing/worklist` | `getBillingWorklist` | required:getBillingWorklist | admin, attorney, staff, accountant | invoices:read |
| billing-worklist, trust-ledger | `POST` | `/api/v1/billing/flat-fees/{matter_id}/apply` | `applyFlatFee` | required:applyFlatFee | admin, attorney, staff | trust:withdraw |
| reports, trust-reports | `GET` | `/api/v1/reports/unbilled-time` | `reportUnbilledTime` | required:reportUnbilledTime | admin, attorney, staff, accountant | reports:read |
| reports, trust-reports | `GET` | `/api/v1/reports/time-by-user` | `reportTimeByUser` | required:reportTimeByUser | admin, attorney, staff, accountant | reports:read |
| reports, trust-reports | `GET` | `/api/v1/reports/ar-aging` | `reportArAging` | required:reportArAging | admin, attorney, staff, accountant | reports:read |
| reports, trust-reports | `GET` | `/api/v1/reports/payments-received` | `reportPaymentsReceived` | required:reportPaymentsReceived | admin, attorney, staff, accountant | reports:read |
| reports, trust-reports | `GET` | `/api/v1/reports/write-offs` | `reportWriteOffs` | required:reportWriteOffs | admin, attorney, staff, accountant | reports:read |
| reports, trust-reports | `GET` | `/api/v1/reports/trust-balances` | `reportTrustBalances` | required:reportTrustBalances | admin, attorney, staff, accountant | trust:read |
| reports, trust-reports | `GET` | `/api/v1/reports/trust-client-ledger` | `reportTrustClientLedger` | required:reportTrustClientLedger | admin, attorney, staff, accountant | trust:read |
| reports, trust-reports | `GET` | `/api/v1/reports/trust-account-ledger` | `reportTrustAccountLedger` | required:reportTrustAccountLedger | admin, attorney, staff, accountant | trust:read |
| reports, trust-reports | `GET` | `/api/v1/reports/reconciliations` | `reportReconciliations` | required:reportReconciliations | admin, attorney, staff, accountant | trust:read |
| reports | `GET` | `/api/v1/reports/doc-tender-spend` | `reportDocTenderSpend` | required:reportDocTenderSpend | admin, attorney, staff, accountant | reports:read |
| trust-accounts | `GET` | `/api/v1/trust-accounts` | `listTrustAccount` | required:listTrustAccount | admin, attorney, staff, accountant | trust:read |
| trust-accounts | `POST` | `/api/v1/trust-accounts` | `createTrustAccount` | required:createTrustAccount | admin | trust:write |
| trust-accounts | `GET` | `/api/v1/trust-accounts/{trust_account_id}` | `getTrustAccount` | required:getTrustAccount | admin, attorney, staff, accountant | trust:read |
| trust-accounts | `PATCH` | `/api/v1/trust-accounts/{trust_account_id}` | `updateTrustAccount` | required:updateTrustAccount | admin | trust:write |
| trust-ledger, trust-below-zero | `GET` | `/api/v1/trust-ledger` | `listTrustEntry` | required:listTrustEntry | admin, attorney, staff, accountant | trust:read |
| trust-ledger, trust-below-zero | `POST` | `/api/v1/trust-ledger` | `postTrustEntry` | required:postTrustEntry | admin, attorney, staff | trust:write, trust:withdraw |
| trust-ledger, trust-below-zero | `GET` | `/api/v1/trust-ledger/{trust_entry_id}` | `getTrustEntry` | required:getTrustEntry | admin, attorney, staff, accountant | trust:read |
| trust-ledger, trust-below-zero, bulk | `POST` | `/api/v1/trust-ledger:bulk` | `bulkTrustEntry` | required:bulkTrustEntry | admin, attorney, staff | trust:write, trust:withdraw |
| trust-ledger | `POST` | `/api/v1/trust-ledger/{trust_entry_id}/reversals` | `reverseTrustEntry` | required:reverseTrustEntry | admin, attorney, staff | trust:withdraw |
| trust-ledger | `GET` | `/api/v1/trust/balances` | `getTrustBalances` | required:getTrustBalances | admin, attorney, staff, accountant | trust:read |
| trust-flags | `GET` | `/api/v1/trust-flags` | `listTrustFlag` | required:listTrustFlag | admin, attorney, staff, accountant | trust:read |
| trust-flags | `GET` | `/api/v1/trust-flags/{trust_flag_id}` | `getTrustFlag` | required:getTrustFlag | admin, attorney, staff, accountant | trust:read |
| trust-flags | `POST` | `/api/v1/trust-flags/{trust_flag_id}/resolve` | `resolveTrustFlag` | required:resolveTrustFlag | admin, attorney, staff | trust:write |
| trust-replenishment | `GET` | `/api/v1/trust-replenishment-requests` | `listTrustReplenishment` | required:listTrustReplenishment | admin, attorney, staff, accountant, client | trust:read |
| trust-replenishment | `POST` | `/api/v1/trust-replenishment-requests` | `createTrustReplenishment` | required:createTrustReplenishment | admin, attorney, staff | trust:write |
| trust-replenishment | `GET` | `/api/v1/trust-replenishment-requests/{replenishment_id}` | `getTrustReplenishment` | required:getTrustReplenishment | admin, attorney, staff, accountant, client | trust:read |
| trust-replenishment, bulk | `POST` | `/api/v1/trust-replenishment-requests:bulk` | `bulkTrustReplenishment` | required:bulkTrustReplenishment | admin, attorney, staff | trust:write |
| trust-replenishment | `POST` | `/api/v1/trust-replenishment-requests/{replenishment_id}/cancel` | `cancelTrustReplenishment` | required:cancelTrustReplenishment | admin, attorney, staff | trust:write |
| trust-replenishment | `POST` | `/api/v1/trust-replenishment-requests/{replenishment_id}/satisfy` | `satisfyTrustReplenishment` | required:satisfyTrustReplenishment | admin, attorney, staff | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust-reconciliations` | `listTrustReconciliation` | required:listTrustReconciliation | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust-reconciliations` | `createTrustReconciliation` | required:createTrustReconciliation | admin, attorney, staff | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust-reconciliations/{reconciliation_id}` | `getTrustReconciliation` | required:getTrustReconciliation | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation, bulk | `POST` | `/api/v1/trust-reconciliations:bulk` | `bulkTrustReconciliation` | required:bulkTrustReconciliation | admin, attorney, staff | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/accounts/{trust_account_id}/statements` | `listBankStatements` | required:listBankStatements | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust/accounts/{trust_account_id}/statements` | `import_bank_statement` | required:import_bank_statement | admin, attorney, staff, accountant | trust:write |
| trust-reconciliation | `POST` | `/api/v1/trust/accounts/{trust_account_id}/statements:preview` | `previewBankStatement` | required:previewBankStatement | admin, attorney, staff, accountant | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/accounts/{trust_account_id}/bank-lines` | `list_bank_lines` | required:list_bank_lines | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `GET` | `/api/v1/trust/accounts/{trust_account_id}/unmatched-entries` | `listUnmatchedTrustEntries` | required:listUnmatchedTrustEntries | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `GET` | `/api/v1/trust/accounts/{trust_account_id}/worksheet` | `get_reconciliation_worksheet` | required:get_reconciliation_worksheet | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust/matches` | `match_trust_entries` | required:match_trust_entries | admin, attorney, staff, accountant | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/matches/{match_id}` | `getTrustMatch` | required:getTrustMatch | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust/matches/{match_id}/unmatch` | `unmatchTrustEntries` | required:unmatchTrustEntries | admin, attorney, staff, accountant | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/match-suggestions` | `listTrustMatchSuggestions` | required:listTrustMatchSuggestions | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust/reconciliations/{reconciliation_id}/signoff` | `sign_reconciliation` | required:sign_reconciliation | admin, attorney, staff, accountant | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/reconciliations/{reconciliation_id}/signoff` | `getReconciliationSignoff` | required:getReconciliationSignoff | admin, attorney, staff, accountant | trust:read |
| trust-reconciliation | `POST` | `/api/v1/trust/reconciliations/{reconciliation_id}/reopen` | `reopenTrustReconciliation` | required:reopenTrustReconciliation | admin | trust:write |
| trust-reconciliation | `GET` | `/api/v1/trust/reconciliations/{reconciliation_id}/report` | `getReconciliationReport` | required:getReconciliationReport | admin, attorney, staff, accountant | trust:read |
| calendar | `GET` | `/api/v1/calendar-events` | `listCalendarEvent` | required:listCalendarEvent | admin, attorney, staff | calendar:read |
| calendar | `POST` | `/api/v1/calendar-events` | `createCalendarEvent` | required:createCalendarEvent | admin, attorney, staff | calendar:write |
| calendar | `GET` | `/api/v1/calendar-events/{calendar_event_id}` | `getCalendarEvent` | required:getCalendarEvent | admin, attorney, staff | calendar:read |
| calendar | `PATCH` | `/api/v1/calendar-events/{calendar_event_id}` | `updateCalendarEvent` | required:updateCalendarEvent | admin, attorney, staff | calendar:write |
| calendar | `DELETE` | `/api/v1/calendar-events/{calendar_event_id}` | `deleteCalendarEvent` | required:deleteCalendarEvent | admin, attorney, staff | calendar:write |
| calendar, bulk | `POST` | `/api/v1/calendar-events:bulk` | `bulkCalendarEvent` | required:bulkCalendarEvent | admin, attorney, staff | calendar:write |
| calendar | `GET` | `/api/v1/calendar/court-proposals` | `listCourtCalendarProposal` | required:listCourtCalendarProposal | admin, attorney, staff | calendar:read |
| calendar | `POST` | `/api/v1/calendar/court-proposals/{proposal_id}/accept` | `acceptCourtCalendarProposal` | required:acceptCourtCalendarProposal | admin, attorney, staff | calendar:write, deadlines:write |
| calendar | `POST` | `/api/v1/calendar/court-proposals/{proposal_id}/decline` | `declineCourtCalendarProposal` | required:declineCourtCalendarProposal | admin, attorney, staff | calendar:write |
| calendar | `POST` | `/api/v1/calendar/court-proposals/{proposal_id}/defer` | `deferCourtCalendarProposal` | required:deferCourtCalendarProposal | admin, attorney, staff | calendar:write |
| calendar | `POST` | `/api/v1/calendar/court-proposals:bulk` | `bulkCourtCalendarProposal` | required:bulkCourtCalendarProposal | admin, attorney, staff | calendar:write, deadlines:write |
| deadlines | `GET` | `/api/v1/deadlines` | `listDeadline` | required:listDeadline | admin, attorney, staff | deadlines:read |
| deadlines | `POST` | `/api/v1/deadlines` | `createDeadline` | required:createDeadline | admin, attorney, staff | deadlines:write |
| deadlines | `GET` | `/api/v1/deadlines/{deadline_id}` | `getDeadline` | required:getDeadline | admin, attorney, staff | deadlines:read |
| deadlines | `PATCH` | `/api/v1/deadlines/{deadline_id}` | `updateDeadline` | required:updateDeadline | admin, attorney, staff | deadlines:write |
| deadlines | `DELETE` | `/api/v1/deadlines/{deadline_id}` | `deleteDeadline` | required:deleteDeadline | admin, attorney, staff | deadlines:write |
| deadlines, bulk | `POST` | `/api/v1/deadlines:bulk` | `bulkDeadline` | required:bulkDeadline | admin, attorney, staff | deadlines:write |
| available-dates | `POST` | `/api/v1/calendar/available-dates` | `previewAvailableDates` | required:previewAvailableDates | admin, attorney, staff | calendar:read |
| calendar-sync | `GET` | `/api/v1/calendar/accounts` | `listCalendarAccounts` | required:listCalendarAccounts | admin | calendar:read |
| calendar-sync | `POST` | `/api/v1/calendar/accounts` | `saveCalendarAccount` | required:saveCalendarAccount | admin | calendar:write |
| calendar-sync | `DELETE` | `/api/v1/calendar/accounts/{account_id}` | `deleteCalendarAccount` | required:deleteCalendarAccount | admin | calendar:write |
| calendar-sync | `GET` | `/api/v1/calendar/links` | `listCalendarLinks` | required:listCalendarLinks | admin, attorney, staff | calendar:read |
| calendar-sync | `POST` | `/api/v1/calendar/links` | `saveCalendarLink` | required:saveCalendarLink | admin, attorney, staff | calendar:write |
| calendar-sync | `DELETE` | `/api/v1/calendar/links/{link_id}` | `deleteCalendarLink` | required:deleteCalendarLink | admin, attorney, staff | calendar:write |
| calendar-sync | `POST` | `/api/v1/calendar/links/{link_id}/sync` | `syncCalendarLink` | required:syncCalendarLink | admin, attorney, staff | calendar:write |
| calendar-sync | `POST` | `/api/v1/calendar/links/{link_id}/test` | `testCalendarLink` | required:testCalendarLink | admin, attorney, staff | calendar:write |
| calendar-sync | `POST` | `/api/v1/calendar/events/{calendar_event_id}/link-matter` | `linkExternalEvent` | required:linkExternalEvent | admin, attorney, staff | calendar:write |
| calendar-sync | `GET` | `/api/v1/calendar/deleted-events` | `listDeletedCalendarEvents` | required:listDeletedCalendarEvents | admin, attorney, staff | calendar:read |
| calendar-sync | `POST` | `/api/v1/calendar/deleted-events/{calendar_event_id}/restore` | `restoreCalendarEvent` | required:restoreCalendarEvent | admin, attorney, staff | calendar:write |
| ical | `GET` | `/api/v1/ical-feeds` | `listIcalFeed` | required:listIcalFeed | admin, attorney, staff | calendar:read |
| ical | `POST` | `/api/v1/ical-feeds` | `createIcalFeed` | required:createIcalFeed | admin, attorney, staff | calendar:write |
| ical | `GET` | `/api/v1/ical-feeds/{feed_id}` | `getIcalFeed` | required:getIcalFeed | admin, attorney, staff | calendar:read |
| ical | `POST` | `/api/v1/ical-feeds/{feed_id}/revoke` | `revokeIcalFeed` | required:revokeIcalFeed | admin, attorney, staff | calendar:write |
| ical | `GET` | `/ical/{secret}.ics` | `downloadIcal` | required:downloadIcal | public | none |
| pasu-tasks | `GET` | `/api/v1/pasu/notices` | `listPasuNoticeHistory` | required:listPasuNoticeHistory | admin, attorney, staff, accountant | notifications:read |
| pasu-tasks | `GET` | `/api/v1/pasu/notices/{notification_id}` | `getPasuNoticeHistory` | required:getPasuNoticeHistory | admin, attorney, staff, accountant | notifications:read |
| pasu-tasks | `GET` | `/api/v1/pasu/tasks` | `listPasuTasks` | required:listPasuTasks | admin, attorney, staff | pasu_tasks:read |
| pasu-tasks | `POST` | `/api/v1/pasu/tasks` | `createPasuTask` | required:createPasuTask | admin, attorney, staff | pasu_tasks:write |
| pasu-tasks | `GET` | `/api/v1/pasu/tasks/{task_id}` | `getPasuTask` | required:getPasuTask | admin, attorney, staff | pasu_tasks:read |
| pasu-tasks | `PATCH` | `/api/v1/pasu/tasks/{task_id}` | `updatePasuTask` | required:updatePasuTask | admin, attorney, staff | pasu_tasks:write, pasu_tasks:read |
| pasu-tasks | `POST` | `/api/v1/pasu/tasks/{task_id}/assignment` | `assignPasuTask` | required:assignPasuTask | admin, attorney, staff | pasu_tasks:write, pasu_tasks:read |
| pasu-tasks | `POST` | `/api/v1/pasu/tasks/{task_id}/artifact` | `linkPasuTaskArtifact` | required:linkPasuTaskArtifact | admin, attorney, staff | pasu_tasks:write, pasu_tasks:read, files:read |
| pasu-tasks | `GET` | `/api/v1/pasu/tasks/{task_id}/comments` | `listPasuTaskComments` | required:listPasuTaskComments | admin, attorney, staff | pasu_tasks:read |
| pasu-tasks | `POST` | `/api/v1/pasu/tasks/{task_id}/comments` | `commentOnPasuTask` | required:commentOnPasuTask | admin, attorney, staff | pasu_tasks:write |
| pasu-tasks | `GET` | `/api/v1/pasu/inbox` | `listPasuInbox` | required:listPasuInbox | admin, attorney, staff | pasu_inbox:read |
| pasu-tasks | `POST` | `/api/v1/pasu/inbox` | `sendPasuInboxHandoff` | required:sendPasuInboxHandoff | admin, attorney, staff | pasu_inbox:write |
| pasu-tasks | `POST` | `/api/v1/pasu/inbox/{inbox_id}/delegate` | `delegatePasuInboxHandoff` | required:delegatePasuInboxHandoff | admin, attorney, staff | pasu_inbox:write |
| pasu-tasks | `POST` | `/api/v1/pasu/inbox/{inbox_id}/accept` | `acceptPasuInboxHandoff` | required:acceptPasuInboxHandoff | admin, attorney, staff | pasu_inbox:write |
| pasu-assistant | `GET` | `/api/v1/pasu/assistant/plans` | `listPasuAssistantPlans` | required:listPasuAssistantPlans | admin, attorney, staff | pasu_assistant:read |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/plans` | `proposePasuAssistantPlan` | required:proposePasuAssistantPlan | admin, attorney, staff | pasu_assistant:write, files:read |
| pasu-assistant | `GET` | `/api/v1/pasu/assistant/plans/{plan_id}` | `getPasuAssistantPlan` | required:getPasuAssistantPlan | admin, attorney, staff | pasu_assistant:read |
| pasu-assistant | `PATCH` | `/api/v1/pasu/assistant/plans/{plan_id}` | `editPasuAssistantPlan` | required:editPasuAssistantPlan | admin, attorney, staff | pasu_assistant:write, files:read |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/plans/{plan_id}/decision` | `decidePasuAssistantPlan` | required:decidePasuAssistantPlan | admin, attorney, staff | pasu_assistant:write, pasu_tasks:write |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/plans/{plan_id}/runs` | `startPasuAssistantRun` | required:startPasuAssistantRun | admin, attorney, staff | pasu_assistant:write |
| pasu-assistant | `GET` | `/api/v1/pasu/assistant/runs/{run_id}` | `getPasuAssistantRun` | required:getPasuAssistantRun | admin, attorney, staff | pasu_assistant:read |
| pasu-assistant | `GET` | `/api/v1/pasu/assistant/runs/{run_id}/stages/{stage_id}/orientation` | `getPasuAssistantOrientation` | required:getPasuAssistantOrientation | admin, attorney, staff | pasu_assistant:read |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/stages/{stage_id}/execute` | `executePasuAssistantStage` | required:executePasuAssistantStage | admin, attorney, staff | pasu_assistant:write, pasu_assistant:read, pasu_tasks:read, pasu_tasks:write, files:read, files:write |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/stages/{stage_id}/resume` | `resumePasuAssistantStage` | required:resumePasuAssistantStage | admin, attorney, staff | pasu_assistant:write, pasu_assistant:read, pasu_tasks:read, pasu_tasks:write, files:read, files:write |
| pasu-assistant | `POST` | `/api/v1/pasu/assistant/stages/{stage_id}/review` | `reviewPasuAssistantStage` | required:reviewPasuAssistantStage | admin, attorney, staff | pasu_assistant:write, pasu_tasks:read, pasu_tasks:write |
| files | `GET` | `/api/v1/files` | `listFile` | required:listFile | admin, attorney, staff, accountant, client | files:read |
| files, file-uploads | `POST` | `/api/v1/files` | `publishFile` | required:publishFile | admin, attorney, staff, client | files:write |
| files | `GET` | `/api/v1/files/{file_id}` | `getFile` | required:getFile | admin, attorney, staff, accountant, client | files:read |
| files | `PATCH` | `/api/v1/files/{file_id}` | `updateFileMetadata` | required:updateFileMetadata | admin, attorney, staff | files:write |
| files, file-uploads, bulk | `POST` | `/api/v1/files:bulk` | `bulkFile` | required:bulkFile | admin, attorney, staff | files:write |
| files, file-uploads, doc-tender | `GET` | `/api/v1/files/unassigned/{upload_id}` | `reviewUnassignedFile` | required:reviewUnassignedFile | admin, attorney, staff | files:read |
| files, file-uploads | `POST` | `/api/v1/files/publication-grants` | `issueFilePublicationGrant` | required:issueFilePublicationGrant | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/rename` | `renameFile` | required:renameFile | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/move` | `moveFile` | required:moveFile | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/status` | `markFileStatus` | required:markFileStatus | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/trash` | `trashFile` | required:trashFile | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/restore` | `restoreFile` | required:restoreFile | admin, attorney, staff | files:write |
| files | `POST` | `/api/v1/files/{file_id}/purge` | `purgeFile` | required:purgeFile | admin | files:write |
| file-versions | `GET` | `/api/v1/files/{file_id}/versions` | `listFileVersions` | required:listFileVersions | admin, attorney, staff, accountant, client | files:read |
| file-versions, file-uploads | `POST` | `/api/v1/files/{file_id}/versions` | `addFileVersion` | required:addFileVersion | admin, attorney, staff | files:write |
| files, edit-history | `GET` | `/api/v1/files/{file_id}/history` | `historyFile` | required:historyFile | admin, attorney, staff, accountant | files:read |
| files, conversions | `GET` | `/api/v1/files/{file_id}/links` | `listFileLinks` | required:listFileLinks | admin, attorney, staff, accountant, client | files:read |
| files | `POST` | `/api/v1/files/{file_id}/links` | `createFileLink` | required:createFileLink | admin, attorney, staff, client | files:write |
| file-versions, quarantine | `GET` | `/api/v1/files/{file_id}/versions/{version_id}/download` | `downloadFileVersion` | required:downloadFileVersion | admin, attorney, staff, accountant, client | files:read |
| file-share-links | `GET` | `/api/v1/files/{file_id}/share-link` | `getFileShareLink` | required:getFileShareLink | admin, attorney, staff | files:read, files:share |
| file-share-links | `GET` | `/share/f/{share_token}` | `downloadFileShareLink` | required:downloadFileShareLink | public | none |
| file-versions | `POST` | `/api/v1/files/{file_id}/versions/{version_id}/restore` | `restoreFileVersion` | required:restoreFileVersion | admin, attorney, staff | files:write |
| quarantine | `POST` | `/api/v1/files/{file_id}/versions/{version_id}/quarantine` | `quarantineFileVersion` | required:quarantineFileVersion | admin, attorney, staff | files:write |
| file-renditions | `GET` | `/api/v1/files/{file_id}/renditions` | `listFileRenditions` | required:listFileRenditions | admin, attorney, staff, accountant, client | files:read |
| file-renditions | `GET` | `/api/v1/files/{file_id}/renditions/{rendition_id}` | `downloadFileRendition` | required:downloadFileRendition | admin, attorney, staff, accountant, client | files:read |
| file-uploads | `POST` | `/api/v1/file-uploads` | `createFileUpload` | required:createFileUpload | admin, attorney, staff, client | files:write |
| file-uploads | `GET` | `/api/v1/file-uploads/{upload_id}` | `getFileUpload` | required:getFileUpload | admin, attorney, staff, client | files:write |
| file-uploads | `PUT` | `/api/v1/file-uploads/{upload_id}` | `putFileChunk` | required:putFileChunk | admin, attorney, staff, client | files:write |
| file-uploads | `POST` | `/api/v1/file-uploads/{upload_id}/complete` | `completeFileUpload` | required:completeFileUpload | admin, attorney, staff, client | files:write |
| files | `POST` | `/api/v1/file-archives` | `createFileArchive` | required:createFileArchive | admin, attorney, staff, accountant, client | files:read |
| folders | `GET` | `/api/v1/folders` | `listFolder` | required:listFolder | admin, attorney, staff | files:read |
| folders | `POST` | `/api/v1/folders` | `createFolder` | required:createFolder | admin, attorney, staff | files:write |
| folders | `GET` | `/api/v1/folders/{folder_id}` | `getFolder` | required:getFolder | admin, attorney, staff | files:read |
| folders | `PATCH` | `/api/v1/folders/{folder_id}` | `updateFolder` | required:updateFolder | admin, attorney, staff | files:write |
| folders | `DELETE` | `/api/v1/folders/{folder_id}` | `deleteFolder` | required:deleteFolder | admin, attorney, staff | files:write |
| edit-locks, editor | `POST` | `/api/v1/files/{file_id}/lock` | `acquireEditLock` | required:acquireEditLock | admin, attorney, staff | files:write |
| edit-locks | `DELETE` | `/api/v1/files/{file_id}/lock` | `releaseEditLock` | required:releaseEditLock | admin, attorney, staff | files:write |
| edit-locks | `POST` | `/api/v1/files/{file_id}/lock/renew` | `renewEditLock` | required:renewEditLock | admin, attorney, staff | files:write |
| editor | `GET` | `/api/v1/editor` | `getEditor` | required:getEditor | admin, attorney, staff, accountant | files:read |
| editor-runs | `GET` | `/api/v1/editor/commands` | `listEditorCommands` | required:listEditorCommands | admin, attorney, staff | editor:run |
| editor-runs | `POST` | `/api/v1/files/{file_id}/editor-runs` | `runEditor` | required:runEditor | admin, attorney, staff | editor:run |
| conversions | `POST` | `/api/v1/files/{file_id}/conversions` | `convertFile` | required:convertFile | admin, attorney, staff | editor:run |
| editor-runs | `POST` | `/api/v1/matters/{matter_id}/pleadings` | `createPleading` | required:createPleading | admin, attorney, staff | editor:run |
| court-profiles | `GET` | `/api/v1/court-profiles` | `listCourtProfile` | required:listCourtProfile | admin, attorney, staff | files:read |
| court-profiles | `POST` | `/api/v1/court-profiles` | `createCourtProfile` | required:createCourtProfile | admin, attorney, staff | files:write |
| court-profiles | `GET` | `/api/v1/court-profiles/{court_profile_id}` | `getCourtProfile` | required:getCourtProfile | admin, attorney, staff | files:read |
| court-profiles | `PATCH` | `/api/v1/court-profiles/{court_profile_id}` | `updateCourtProfile` | required:updateCourtProfile | admin, attorney, staff | files:write |
| court-profiles | `POST` | `/api/v1/court-profiles/{court_profile_id}/verify` | `verifyCourtProfile` | required:verifyCourtProfile | admin, attorney, staff | files:write |
| storage-backends | `GET` | `/api/v1/storage-backends` | `listStorageBackend` | required:listStorageBackend | admin | files:write |
| storage-backends | `POST` | `/api/v1/storage-backends` | `createStorageBackend` | required:createStorageBackend | admin | files:write |
| storage-backends | `GET` | `/api/v1/storage-backends/{storage_backend_id}` | `getStorageBackend` | required:getStorageBackend | admin | files:write |
| storage-backends | `PATCH` | `/api/v1/storage-backends/{storage_backend_id}` | `updateStorageBackend` | required:updateStorageBackend | admin | files:write |
| storage-backends | `POST` | `/api/v1/storage-backends/{storage_backend_id}/test` | `testStorageBackend` | required:testStorageBackend | admin | files:write |
| storage-moves | `GET` | `/api/v1/storage-moves` | `listStorageMove` | required:listStorageMove | admin | files:read |
| storage-moves | `POST` | `/api/v1/storage-moves` | `createStorageMove` | required:createStorageMove | admin | files:write |
| storage-moves | `GET` | `/api/v1/storage-moves/{storage_move_id}` | `getStorageMove` | required:getStorageMove | admin | files:read |
| storage-moves | `POST` | `/api/v1/storage-moves/{storage_move_id}/confirm` | `confirmStorageMove` | required:confirmStorageMove | admin | files:write |
| doc-tender | `GET` | `/api/v1/doc-tender/jobs` | `listDocTenderJobs` | required:listDocTenderJobs | admin, attorney, staff | doc_tender:read |
| doc-tender | `GET` | `/api/v1/doc-tender/jobs/{job_id}` | `getDocTenderJob` | required:getDocTenderJob | admin, attorney, staff | doc_tender:read |
| doc-tender | `POST` | `/api/v1/doc-tender/jobs/{job_id}/retry` | `retryDocTenderJob` | required:retryDocTenderJob | admin, attorney, staff | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/exceptions` | `listDocTenderException` | required:listDocTenderException | admin, attorney, staff | doc_tender:read |
| doc-tender | `GET` | `/api/v1/doc-tender/exceptions/{exception_id}` | `getDocTenderException` | required:getDocTenderException | admin, attorney, staff | doc_tender:read |
| doc-tender | `POST` | `/api/v1/doc-tender/exceptions/{exception_id}/resolve` | `resolveDocTenderException` | required:resolveDocTenderException | admin, attorney, staff | doc_tender:write |
| doc-tender | `GET` | `/api/v1/files/{file_id}/doc-tender-result` | `getDocTenderResult` | required:getDocTenderResult | admin, attorney, staff | doc_tender:read |
| doc-tender | `GET` | `/api/v1/files/{file_id}/doc-tender-status` | `getDocTenderStatus` | required:getDocTenderStatus | admin, attorney, staff | doc_tender:read |
| doc-tender | `GET` | `/api/v1/doc-tender/summaries` | `getDocTenderSummaries` | required:getDocTenderSummaries | admin, attorney, staff | doc_tender:read |
| doc-tender | `POST` | `/api/v1/files/{file_id}/doc-tender-reprocess` | `reprocessDocTenderFile` | required:reprocessDocTenderFile | admin, attorney, staff | doc_tender:write |
| doc-tender | `POST` | `/api/v1/files/{file_id}/doc-tender-rerun` | `rerunDocTenderFile` | required:rerunDocTenderFile | admin, attorney, staff | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/model-choices` | `getDocTenderModelChoices` | required:getDocTenderModelChoices | admin | doc_tender:read |
| doc-tender | `GET` | `/api/v1/doc-tender/categories` | `listDocCategory` | required:listDocCategory | admin, attorney, staff | doc_tender:read |
| doc-tender | `POST` | `/api/v1/doc-tender/categories` | `createDocCategory` | required:createDocCategory | admin | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/categories/{category_id}` | `getDocCategory` | required:getDocCategory | admin, attorney, staff | doc_tender:read |
| doc-tender | `PATCH` | `/api/v1/doc-tender/categories/{category_id}` | `updateDocCategory` | required:updateDocCategory | admin | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/document-types` | `listDocumentType` | required:listDocumentType | admin, attorney, staff | doc_tender:read |
| doc-tender | `POST` | `/api/v1/doc-tender/document-types` | `createDocumentType` | required:createDocumentType | admin | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/document-types/{document_type_id}` | `getDocumentType` | required:getDocumentType | admin, attorney, staff | doc_tender:read |
| doc-tender | `PATCH` | `/api/v1/doc-tender/document-types/{document_type_id}` | `updateDocumentType` | required:updateDocumentType | admin | doc_tender:write |
| doc-tender | `GET` | `/api/v1/doc-tender/naming` | `getDocTenderNaming` | required:getDocTenderNaming | admin, attorney, staff | doc_tender:read |
| doc-tender | `PUT` | `/api/v1/doc-tender/naming` | `putDocTenderNaming` | required:putDocTenderNaming | admin | doc_tender:write |
| search | `GET` | `/api/v1/search` | `search` | required:search | admin, attorney, staff | search:use |
| nav, client-portal | `GET` | `/api/v1/nav/client-context` | `getClientNavContext` | required:getClientNavContext | client | profile:read |
| client-portal, modules | `GET` | `/api/v1/portal/links` | `getPortalLink` | required:getPortalLink | admin, attorney, staff | invoices:read |
| nav | `GET` | `/api/v1/nav/context` | `getNavContext` | required:getNavContext | admin, attorney, staff, accountant | profile:read |
| notifications | `GET` | `/api/v1/notifications` | `listNotification` | required:listNotification | admin, attorney, staff, accountant, client | notifications:read |
| notifications | `POST` | `/api/v1/notifications` | `createNotification` | required:createNotification | admin, attorney, staff | notifications:write |
| notifications | `GET` | `/api/v1/notifications/{notification_id}` | `getNotification` | required:getNotification | admin, attorney, staff, accountant, client | notifications:read |
| notifications | `DELETE` | `/api/v1/notifications/{notification_id}` | `deleteNotification` | required:deleteNotification | admin, attorney, staff | notifications:write |
| notifications | `POST` | `/api/v1/notifications/{notification_id}/read` | `markNotificationRead` | required:markNotificationRead | admin, attorney, staff, accountant, client | notifications:write |
| notifications | `POST` | `/api/v1/notifications:read-all` | `markAllNotificationsRead` | required:markAllNotificationsRead | admin, attorney, staff, accountant, client | notifications:write |
| widgets | `GET` | `/api/v1/widgets` | `listWidgets` | required:listWidgets | admin, attorney, staff, accountant | layouts:read |
| widgets, time-entries | `GET` | `/api/v1/widgets/my-time` | `widgetMyTime` | required:widgetMyTime | admin, attorney, staff | time:read |
| widgets, timers | `GET` | `/api/v1/widgets/running-timer` | `widgetRunningTimer` | required:widgetRunningTimer | admin, attorney, staff | time:read |
| widgets, time-entries | `GET` | `/api/v1/widgets/unbilled` | `widgetUnbilled` | required:widgetUnbilled | admin, attorney, staff, accountant | time:read |
| widgets, matters | `GET` | `/api/v1/widgets/my-open-matters` | `widgetMyOpenMatters` | required:widgetMyOpenMatters | admin, attorney, staff | matters:read |
| widgets, deadlines | `GET` | `/api/v1/widgets/upcoming-deadlines` | `widgetUpcomingDeadlines` | required:widgetUpcomingDeadlines | admin, attorney, staff | deadlines:read |
| widgets, calendar | `GET` | `/api/v1/widgets/todays-calendar` | `widgetTodaysCalendar` | required:widgetTodaysCalendar | admin, attorney, staff | calendar:read |
| widgets, trust-flags | `GET` | `/api/v1/widgets/trust-alerts` | `widgetTrustAlerts` | required:widgetTrustAlerts | admin, attorney, staff, accountant | trust:read |
| widgets, trust-replenishment | `GET` | `/api/v1/widgets/replenishment-requests` | `widgetReplenishmentRequests` | required:widgetReplenishmentRequests | admin, attorney, staff, accountant | trust:read |
| widgets, reports | `GET` | `/api/v1/widgets/ar-aging` | `widgetArAging` | required:widgetArAging | admin, attorney, staff, accountant | reports:read |
| widgets, activity | `GET` | `/api/v1/widgets/recent-activity` | `widgetRecentActivity` | required:widgetRecentActivity | admin, attorney, staff | events:read |
| widgets, conflicts | `GET` | `/api/v1/widgets/pending-conflict-checks` | `widgetPendingConflictChecks` | required:widgetPendingConflictChecks | admin, attorney, staff | conflicts:read |
| widgets, modules | `GET` | `/api/v1/widgets/module-alerts` | `widgetModuleAlerts` | required:widgetModuleAlerts | admin | modules:read |
| layouts | `GET` | `/api/v1/me/layout` | `getCurrentLayout` | required:getCurrentLayout | admin, attorney, staff, accountant | layouts:read |
| layouts | `PUT` | `/api/v1/me/layout` | `putCurrentLayout` | required:putCurrentLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `GET` | `/api/v1/me/layouts` | `listHomeLayout` | required:listHomeLayout | admin, attorney, staff, accountant | layouts:read |
| layouts | `POST` | `/api/v1/me/layouts` | `createHomeLayout` | required:createHomeLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `GET` | `/api/v1/me/layouts/{layout_id}` | `getHomeLayout` | required:getHomeLayout | admin, attorney, staff, accountant | layouts:read |
| layouts | `PATCH` | `/api/v1/me/layouts/{layout_id}` | `updateHomeLayout` | required:updateHomeLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `DELETE` | `/api/v1/me/layouts/{layout_id}` | `deleteHomeLayout` | required:deleteHomeLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `POST` | `/api/v1/me/layouts/{layout_id}/default` | `setDefaultLayout` | required:setDefaultLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `POST` | `/api/v1/me/layouts/{layout_id}/apply` | `applyLayout` | required:applyLayout | admin, attorney, staff, accountant | layouts:write |
| layouts | `POST` | `/api/v1/me/layout/panels/{panel}/{op}` | `movePanel` | required:movePanel | admin, attorney, staff, accountant | layouts:write |
| layouts | `GET` | `/api/v1/layout-pages` | `listLayoutPages` | required:listLayoutPages | admin, attorney, staff, accountant | layouts:read |
| layouts, role-layouts | `GET` | `/api/v1/me/layout-reset-options` | `listLayoutResetOptions` | required:listLayoutResetOptions | admin, attorney, staff, accountant | layouts:read |
| role-layouts | `GET` | `/api/v1/role-layouts/{role}` | `getRoleLayout` | required:getRoleLayout | admin | layouts:read |
| role-layouts | `PUT` | `/api/v1/role-layouts/{role}` | `putRoleLayout` | required:putRoleLayout | admin | layouts:write |
| help | `GET` | `/api/v1/help/sections` | `listHelpSection` | required:listHelpSection | admin, attorney, staff, accountant | help:read |
| help | `POST` | `/api/v1/help/sections` | `createHelpSection` | required:createHelpSection | admin | help:write |
| help | `GET` | `/api/v1/help/sections/{section_id}` | `getHelpSection` | required:getHelpSection | admin, attorney, staff, accountant | help:read |
| help | `PATCH` | `/api/v1/help/sections/{section_id}` | `updateHelpSection` | required:updateHelpSection | admin | help:write |
| help | `DELETE` | `/api/v1/help/sections/{section_id}` | `deleteHelpSection` | required:deleteHelpSection | admin | help:write |
| help | `GET` | `/api/v1/help/items` | `listHelpItem` | required:listHelpItem | admin, attorney, staff, accountant | help:read |
| help | `POST` | `/api/v1/help/items` | `createHelpItem` | required:createHelpItem | admin | help:write |
| help | `GET` | `/api/v1/help/items/{item_id}` | `getHelpItem` | required:getHelpItem | admin, attorney, staff, accountant | help:read |
| help | `PATCH` | `/api/v1/help/items/{item_id}` | `updateHelpItem` | required:updateHelpItem | admin | help:write |
| help | `DELETE` | `/api/v1/help/items/{item_id}` | `deleteHelpItem` | required:deleteHelpItem | admin | help:write |
| help-guide | `GET` | `/api/v1/help/topics` | `listHelpTopics` | required:listHelpTopics | admin, attorney, staff, accountant | help:read |
| help-guide | `GET` | `/api/v1/help/topics/{topic_id}` | `getHelpTopic` | required:getHelpTopic | admin, attorney, staff, accountant | help:read |
| help-guide | `GET` | `/api/v1/help/guide` | `getHelpGuide` | required:getHelpGuide | admin, attorney, staff, accountant, client | help:read |
| help-guide | `GET` | `/api/v1/help/guide.pdf` | `getHelpGuidePdf` | required:getHelpGuidePdf | admin, attorney, staff, accountant, client | help:read |
| help-guide | `GET` | `/api/v1/help/guide.okf.zip` | `getHelpGuideOkf` | required:getHelpGuideOkf | admin, attorney, staff, accountant, client | help:read |
| help-guide | `GET` | `/api/v1/help/answers` | `findHelpAnswers` | required:findHelpAnswers | admin, attorney, staff, accountant | help:read |
| help-guide | `GET` | `/help/guide` | `getHelpGuideAlias` | alias:getHelpGuide | admin, attorney, staff, accountant, client | help:read |
| help-guide | `GET` | `/help/guide.pdf` | `getHelpGuidePdfAlias` | alias:getHelpGuidePdf | admin, attorney, staff, accountant, client | help:read |
| help-guide | `GET` | `/help/guide.okf.zip` | `getHelpGuideOkfAlias` | alias:getHelpGuideOkf | admin, attorney, staff, accountant, client | help:read |
| module-help | `GET` | `/api/v1/help/modules/{module_id}/pages` | `listModuleHelpPages` | required:listModuleHelpPages | admin, attorney, staff, accountant | help:read |
| module-help | `POST` | `/api/v1/help/modules/{module_id}/pages` | `createModuleHelpPage` | required:createModuleHelpPage | public | help:write |
| module-help | `PUT` | `/api/v1/help/modules/{module_id}/pages` | `replaceModuleHelpPages` | required:replaceModuleHelpPages | public | help:write |
| module-help | `DELETE` | `/api/v1/help/modules/{module_id}/pages/{page_id}` | `deleteModuleHelpPage` | required:deleteModuleHelpPage | public | help:write |
| activity, events | `GET` | `/api/v1/events` | `listEvents` | required:listEvents | admin, attorney, staff | events:read |
| events | `POST` | `/api/v1/events` | `createEvent` | required:createEvent | admin, attorney, staff | events:write |
| events, bulk | `POST` | `/api/v1/events:bulk` | `bulkEvent` | required:bulkEvent | admin, attorney, staff | events:write |
| audit | `GET` | `/api/v1/audit-log` | `listAuditLog` | required:listAuditLog | admin | audit:read |
| webhooks | `GET` | `/api/v1/webhook-deliveries` | `listWebhookDeliveries` | required:listWebhookDeliveries | admin | webhooks:read |
| settings | `GET` | `/api/v1/settings` | `listSettings` | required:listSettings | admin | settings:read |
| settings | `GET` | `/api/v1/settings/{setting_key}` | `getSetting` | required:getSetting | admin | settings:read |
| settings | `PATCH` | `/api/v1/settings/{setting_key}` | `updateSetting` | required:updateSetting | admin | settings:write |
| settings | `POST` | `/api/v1/settings/{setting_key}/reset` | `resetSetting` | required:resetSetting | admin | settings:write |
| appearance | `GET` | `/api/v1/settings/appearance` | `getAppearance` | required:getAppearance | admin, attorney, staff, accountant | settings:read |
| appearance | `PUT` | `/api/v1/settings/appearance` | `putAppearance` | required:putAppearance | admin | settings:write |
| ai | `GET` | `/api/v1/ai/providers` | `listAiProviders` | required:listAiProviders | admin | ai:admin |
| ai | `PUT` | `/api/v1/ai/providers/{provider}/key` | `putAiProviderKey` | required:putAiProviderKey | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/providers/{provider}/check` | `checkAiProvider` | required:checkAiProvider | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/calls` | `createAiCall` | required:createAiCall | admin, attorney, staff | ai:use |
| ai | `GET` | `/api/v1/ai/calls` | `listAiCalls` | required:listAiCalls | admin | ai:admin |
| mail | `PUT` | `/api/v1/mail/smtp-password` | `putSmtpPassword` | required:putSmtpPassword | admin | settings:write |
| mail | `POST` | `/api/v1/mail/test` | `testMail` | required:testMail | admin | settings:write |
| mail | `POST` | `/api/v1/mail/messages` | `sendModuleMail` | required:sendModuleMail | public | mail:send |
| mail | `POST` | `/api/v1/mail/matches` | `matchMail` | required:matchMail | admin, attorney, staff | matters:read, contacts:read |
| mail | `POST` | `/api/v1/mail/filing-grants` | `issueMailFilingGrant` | required:issueMailFilingGrant | public | notes:write, files:write |
| problem-reports | `GET` | `/api/v1/problem-reports` | `listProblemReport` | required:listProblemReport | admin | settings:read |
| problem-reports | `POST` | `/api/v1/problem-reports` | `createProblemReport` | required:createProblemReport | admin, attorney, staff, accountant | profile:write |
| problem-reports | `GET` | `/api/v1/problem-reports/{problem_report_id}` | `getProblemReport` | required:getProblemReport | admin | settings:read |
| seats | `GET` | `/api/v1/system/seats` | `getSeatCount` | required:getSeatCount | admin | settings:read |
| backups | `GET` | `/api/v1/backups` | `listBackup` | required:listBackup | admin | backups:admin |
| backups | `POST` | `/api/v1/backups` | `createBackup` | required:createBackup | admin | backups:admin |
| backups | `GET` | `/api/v1/backups/{backup_id}` | `getBackup` | required:getBackup | admin | backups:admin |
| backups | `DELETE` | `/api/v1/backups/{backup_id}` | `deleteBackup` | required:deleteBackup | admin | backups:admin |
| backups | `GET` | `/api/v1/backups/{backup_id}/download` | `downloadBackup` | required:downloadBackup | admin | backups:admin |
| backup-destinations | `GET` | `/api/v1/backup-destinations` | `listBackupDestination` | required:listBackupDestination | admin | backups:admin |
| backup-destinations | `POST` | `/api/v1/backup-destinations` | `createBackupDestination` | required:createBackupDestination | admin | backups:admin |
| backup-destinations | `GET` | `/api/v1/backup-destinations/{destination_id}` | `getBackupDestination` | required:getBackupDestination | admin | backups:admin |
| backup-destinations | `PATCH` | `/api/v1/backup-destinations/{destination_id}` | `updateBackupDestination` | required:updateBackupDestination | admin | backups:admin |
| backup-destinations | `DELETE` | `/api/v1/backup-destinations/{destination_id}` | `deleteBackupDestination` | required:deleteBackupDestination | admin | backups:admin |
| backup-destinations | `POST` | `/api/v1/backup-destinations/{destination_id}/test` | `testBackupDestination` | required:testBackupDestination | admin | backups:admin |
| restores | `GET` | `/api/v1/restores` | `listRestore` | required:listRestore | admin | backups:admin |
| restores | `POST` | `/api/v1/restores` | `createRestore` | required:createRestore | admin | backups:admin |
| restores | `GET` | `/api/v1/restores/{restore_id}` | `getRestore` | required:getRestore | admin | backups:admin |
| restores | `GET` | `/api/v1/restores/scheduled` | `getScheduledRestore` | required:getScheduledRestore | admin | backups:admin |
| restores | `DELETE` | `/api/v1/restores/scheduled` | `cancelScheduledRestore` | required:cancelScheduledRestore | admin | backups:admin |
| restores | `GET` | `/api/v1/restore-notice` | `getRestoreNotice` | required:getRestoreNotice | admin, attorney, staff, accountant, client | profile:read |
| backups, restores | `POST` | `/api/v1/backup-uploads` | `createBackupUpload` | required:createBackupUpload | admin | backups:admin |
| carryovers, restores | `GET` | `/api/v1/carryovers` | `listCarryover` | required:listCarryover | admin | backups:admin |
| carryovers, restores | `GET` | `/api/v1/carryovers/{carryover_id}` | `getCarryover` | required:getCarryover | admin | backups:admin |
| carryovers, restores | `DELETE` | `/api/v1/carryovers/{carryover_id}` | `deleteCarryover` | required:deleteCarryover | admin | backups:admin |
| carryovers, restores | `POST` | `/api/v1/carryovers/{carryover_id}/bring-back` | `bringBackCarryover` | required:bringBackCarryover | admin | backups:admin |
| carryovers | `GET` | `/api/v1/carryovers/{carryover_id}/jobs/{job_id}` | `getCarryoverJob` | required:getCarryoverJob | admin | backups:admin |
| carryovers | `POST` | `/api/v1/carryovers/{carryover_id}/leave-out` | `leaveOutCarryover` | required:leaveOutCarryover | admin | backups:admin |
| updates | `GET` | `/api/v1/updates` | `listUpdates` | required:listUpdates | admin | updates:admin |
| updates | `POST` | `/api/v1/updates` | `startUpdate` | required:startUpdate | admin | updates:admin |
| modules | `GET` | `/api/v1/modules` | `listModules` | required:listModules | admin | modules:read |
| modules, marketplace | `POST` | `/api/v1/modules` | `installModule` | required:installModule | admin | modules:write |
| modules | `GET` | `/api/v1/modules/{module_id}` | `getModule` | required:getModule | admin | modules:read |
| modules, marketplace | `POST` | `/api/v1/modules/{module_id}/report` | `reportModule` | required:reportModule | admin | modules:write |
| modules | `POST` | `/api/v1/modules/{module_id}/permissions` | `decideModulePermissions` | required:decideModulePermissions | admin | modules:write |
| modules | `POST` | `/api/v1/modules/{module_id}/enable` | `enableModule` | required:enableModule | admin | modules:write |
| modules | `POST` | `/api/v1/modules/{module_id}/disable` | `disableModule` | required:disableModule | admin | modules:write |
| modules | `POST` | `/api/v1/modules/{module_id}/uninstall` | `uninstallModule` | required:uninstallModule | admin | modules:write |
| modules | `POST` | `/api/v1/modules/{module_id}/update` | `updateModule` | required:updateModule | admin | modules:write |
| modules | `GET` | `/api/v1/modules/{module_id}/settings` | `getModuleSettings` | required:getModuleSettings | admin | modules:read |
| modules | `PUT` | `/api/v1/modules/{module_id}/settings` | `putModuleSettings` | required:putModuleSettings | admin | modules:write |
| modules | `PUT` | `/api/v1/modules/{module_id}/own-settings` | `putOwnModuleSettings` | required:putOwnModuleSettings | admin | module_settings:write |
| modules, profile | `POST` | `/api/v1/me/module-devices` | `createModuleDeviceGrant` | required:createModuleDeviceGrant | admin, attorney, staff | none |
| modules, profile | `GET` | `/api/v1/me/module-devices` | `listModuleDeviceGrants` | required:listModuleDeviceGrants | admin, attorney, staff | profile:read |
| modules, profile | `DELETE` | `/api/v1/me/module-devices/{device_id}` | `revokeModuleDeviceGrant` | required:revokeModuleDeviceGrant | admin, attorney, staff | profile:write |
| modules | `POST` | `/api/v1/modules/{module_id}/device-context-tokens` | `exchangeModuleDeviceGrant` | required:exchangeModuleDeviceGrant | public | modules:read |
| modules | `PUT` | `/api/v1/modules/{module_id}/secrets/{name}` | `putModuleSecret` | required:putModuleSecret | public | module_secrets:write |
| modules | `GET` | `/api/v1/modules/{module_id}/secrets/{name}` | `getModuleSecret` | required:getModuleSecret | public | module_secrets:write |
| modules | `DELETE` | `/api/v1/modules/{module_id}/secrets/{name}` | `deleteModuleSecret` | required:deleteModuleSecret | public | module_secrets:write |
| modules | `POST` | `/api/v1/modules/{module_id}/context-tokens` | `createModuleContextToken` | required:createModuleContextToken | admin, attorney, staff, accountant, client | modules:read |
| modules | `GET` | `/api/v1/modules/contract-links` | `listModuleContractLinks` | required:listModuleContractLinks | admin | modules:read |
| modules | `POST` | `/api/v1/modules/contract-links` | `createModuleContractLink` | required:createModuleContractLink | admin | modules:write |
| modules | `GET` | `/api/v1/modules/setup-plan` | `planModuleSetup` | required:planModuleSetup | admin | modules:read |
| modules | `POST` | `/api/v1/modules/setup` | `startModuleSetup` | required:startModuleSetup | admin | modules:write |
| modules | `GET` | `/api/v1/modules/setup` | `listModuleSetup` | required:listModuleSetup | admin | modules:read |
| modules | `GET` | `/api/v1/modules/contract-link-options` | `listModuleContractLinkOptions` | required:listModuleContractLinkOptions | admin | modules:read |
| modules | `DELETE` | `/api/v1/modules/contract-links/{link_id}` | `deleteModuleContractLink` | required:deleteModuleContractLink | admin | modules:write |
| modules | `GET` | `/api/v1/modules/contracts/{contract}/providers` | `listModuleContractProviders` | required:listModuleContractProviders | public | contracts:call |
| modules | `POST` | `/api/v1/modules/contracts/{contract}/{operation}` | `callModuleContract` | required:callModuleContract | public | contracts:call |
| modules | `POST` | `/api/v1/modules/contracts/{contract}/events` | `pushModuleContractEvent` | required:pushModuleContractEvent | public | contracts:provide |
| modules | `GET` | `/api/v1/modules/banners` | `listModuleBanners` | required:listModuleBanners | admin | modules:read |
| modules | `PUT` | `/api/v1/modules/banner-order` | `putModuleBannerOrder` | required:putModuleBannerOrder | admin | modules:write |
| marketplace | `GET` | `/api/v1/marketplace/listings` | `listMarketplaceListings` | required:listMarketplaceListings | admin | modules:read |
| marketplace | `GET` | `/api/v1/marketplace/listings/{listing_id}` | `getMarketplaceListing` | required:getMarketplaceListing | admin | modules:read |
| marketplace | `GET` | `/api/v1/module-alerts` | `listModuleAlert` | required:listModuleAlert | admin | modules:read |
| marketplace | `GET` | `/api/v1/module-alerts/{alert_id}` | `getModuleAlert` | required:getModuleAlert | admin | modules:read |
| modules | `GET` | `/api/v1/trusted-signing-keys` | `listTrustedKey` | required:listTrustedKey | admin | modules:read |
| modules | `POST` | `/api/v1/trusted-signing-keys` | `createTrustedKey` | required:createTrustedKey | admin | modules:write |
| modules | `GET` | `/api/v1/trusted-signing-keys/{key_id}` | `getTrustedKey` | required:getTrustedKey | admin | modules:read |
| modules | `PATCH` | `/api/v1/trusted-signing-keys/{key_id}` | `updateTrustedKey` | required:updateTrustedKey | admin | modules:write |
| modules | `DELETE` | `/api/v1/trusted-signing-keys/{key_id}` | `deleteTrustedKey` | required:deleteTrustedKey | admin | modules:write |
| modules | `POST` | `/api/v1/trusted-signing-keys/{key_id}/restore` | `restoreTrustedKey` | required:restoreTrustedKey | admin | modules:write |
| domain-replacement | `GET` | `/api/v1/domain-handlers` | `listDomainHandlers` | required:listDomainHandlers | admin | modules:read |
| domain-replacement | `PUT` | `/api/v1/domain-handlers/{domain}` | `putDomainHandler` | required:putDomainHandler | admin | modules:write |
| modules, inbound-webhooks | `POST` | `/hooks/{module_id}/{hook_id}` | `postInboundWebhook` | required:postInboundWebhook | public | none |
| payments | `POST` | `/api/v1/portal/pay/init` | `initPortalPay` | required:initPortalPay | client | payments:write, trust:write |
| payments | `POST` | `/api/v1/portal/pay` | `chargePortalPay` | required:chargePortalPay | client | payments:write, trust:write |
| payments | `POST` | `/api/v1/portal/pay/client-error` | `logPaymentClientError` | required:logPaymentClientError | admin, attorney, staff, client | payments:write |
| payments | `POST` | `/api/v1/operating/pay` | `chargeOperatingFee` | required:chargeOperatingFee | admin, attorney, staff, client | payments:write |
| payments | `GET` | `/api/v1/payments/hosted-fields` | `getPaymentHostedFields` | required:getPaymentHostedFields | admin, attorney, staff, accountant, client | payments:read |
| payments | `GET` | `/api/v1/invoices/{invoice_id}/payability` | `getInvoicePayability` | required:getInvoicePayability | admin, attorney, staff, accountant, client | invoices:read |
| payments | `GET` | `/api/v1/matters/{matter_id}/payability` | `getMatterPayability` | required:getMatterPayability | admin, attorney, staff, client | matters:read |
| payments | `POST` | `/api/v1/payments/check-lawpay` | `checkLawPaySettings` | required:checkLawPaySettings | admin | payments:read |
| payments | `GET` | `/api/v1/payments/consult-fees` | `getConsultFees` | required:getConsultFees | admin, attorney, staff, accountant | settings:read |
| payments | `POST` | `/api/v1/operating/payments/{payment_id}/attach` | `attachOperatingIntakePayment` | required:attachOperatingIntakePayment | admin, attorney, staff | payments:write |
| modules | `POST` | `/api/v1/intake-workflow-adoptions` | `adoptIntakeWorkflow` | required:adoptIntakeWorkflow | admin, attorney, staff | matters:write |
| conflicts | `GET` | `/api/v1/matters/{matter_id}/conflict-audit-records` | `listConflictAuditRecords` | required:listConflictAuditRecords | admin, attorney, staff | conflicts:read, matters:read |
| payments | `GET` | `/api/v1/operating/payments/{payment_id}` | `getOperatingIntakePayment` | required:getOperatingIntakePayment | admin, attorney, staff | payments:read |
| payments | `POST` | `/api/v1/operating/payments/{payment_id}/write-failure` | `reportOperatingIntakeWriteFailure` | required:reportOperatingIntakeWriteFailure | admin, attorney, staff | payments:write |
| payments | `POST` | `/hooks/lawpay` | `receiveLawPayWebhook` | required:receiveLawPayWebhook | public | none |
| payments | `GET` | `/api/v1/invoice-autopay` | `list_invoice_autopay` | required:list_invoice_autopay | admin, attorney, staff, accountant, client | payments:read |
| payments | `GET` | `/api/v1/invoice-autopay/{autopay_id}` | `getInvoiceAutopay` | required:getInvoiceAutopay | admin, attorney, staff, accountant, client | payments:read |
| payments | `POST` | `/api/v1/invoice-autopay/{autopay_id}/stop` | `stop_invoice_autopay` | required:stop_invoice_autopay | admin, attorney, staff, client | payments:write |
| payments | `POST` | `/api/v1/invoice-autopay/{autopay_id}/charges/{charge_id}/checked` | `markInvoiceAutopayChargeChecked` | required:markInvoiceAutopayChargeChecked | admin, attorney, staff, client | payments:write |
| payment-plans | `GET` | `/api/v1/payment-plans` | `listPaymentPlans` | required:listPaymentPlans | admin, attorney, staff, accountant, client | payments:read |
| payment-plans | `POST` | `/api/v1/payment-plans` | `createPaymentPlan` | required:createPaymentPlan | admin, attorney, staff | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/preview` | `previewPaymentPlan` | required:previewPaymentPlan | admin, attorney, staff | payments:write |
| payment-plans | `GET` | `/api/v1/payment-plans/{plan_id}` | `getPaymentPlan` | required:getPaymentPlan | admin, attorney, staff, accountant, client | payments:read |
| payment-plans | `PATCH` | `/api/v1/payment-plans/{plan_id}` | `updatePaymentPlan` | required:updatePaymentPlan | admin, attorney, staff | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/withdraw` | `withdrawPaymentPlan` | required:withdrawPaymentPlan | admin, attorney, staff | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/cancel` | `cancelPaymentPlan` | required:cancelPaymentPlan | admin, attorney, staff, client | payments:write |
| payment-plans | `GET` | `/api/v1/payment-plans/{plan_id}/occurrences` | `listPaymentPlanOccurrences` | required:listPaymentPlanOccurrences | admin, attorney, staff, accountant, client | payments:read |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/authorize` | `authorizePaymentPlan` | required:authorizePaymentPlan | admin, attorney, staff, client | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/method` | `updatePaymentPlanMethod` | required:updatePaymentPlanMethod | client | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/take-installment` | `takePaymentPlanInstallment` | required:takePaymentPlanInstallment | admin, attorney, staff | payments:write |
| payment-plans | `POST` | `/api/v1/payment-plans/{plan_id}/checked` | `markPaymentPlanChecked` | required:markPaymentPlanChecked | admin, attorney, staff | payments:write |
| ai | `GET` | `/api/v1/ai/connections` | `getPasuAiRegistry` | required:getPasuAiRegistry | admin | ai:admin |
| ai | `PUT` | `/api/v1/ai/connections` | `putPasuAiConnections` | required:putPasuAiConnections | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/connections/check` | `checkPasuAiConnection` | required:checkPasuAiConnection | admin | ai:admin |
| ai | `GET` | `/api/v1/ai/setup` | `getAiSetup` | required:getAiSetup | admin | ai:admin |
| ai | `PUT` | `/api/v1/ai/setup/jobs` | `chooseAiModels` | required:chooseAiModels | admin | ai:admin |
| ai | `PUT` | `/api/v1/ai/setup/decision` | `chooseDecisionModel` | required:chooseDecisionModel | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/decision/try` | `tryDecisionModel` | required:tryDecisionModel | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/keys` | `addAiKey` | required:addAiKey | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/opencode` | `importOpenCodeSettings` | required:importOpenCodeSettings | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/sign-ins` | `startAiSignIn` | required:startAiSignIn | admin | ai:admin |
| ai | `GET` | `/api/v1/ai/setup/sign-ins/{sign_in_id}` | `getAiSignIn` | required:getAiSignIn | admin | ai:admin |
| ai | `DELETE` | `/api/v1/ai/setup/sign-ins/{sign_in_id}` | `cancelAiSignIn` | required:cancelAiSignIn | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/sign-ins/{sign_in_id}/code` | `sendAiSignInCode` | required:sendAiSignInCode | admin | ai:admin |
| ai | `PATCH` | `/api/v1/ai/setup/connections/{connection_id}` | `updateAiConnection` | required:updateAiConnection | admin | ai:admin |
| ai | `DELETE` | `/api/v1/ai/setup/connections/{connection_id}` | `disconnectAi` | required:disconnectAi | admin | ai:admin |
| ai | `POST` | `/api/v1/ai/setup/connections/{connection_id}/refresh` | `refreshAiConnection` | required:refreshAiConnection | admin | ai:admin |
| pasu-chat | `GET` | `/api/v1/pasu/chat/conversations` | `listPasuChatConversations` | required:listPasuChatConversations | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations` | `createPasuChatConversation` | required:createPasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/conversations/{conversation_id}` | `getPasuChatConversation` | required:getPasuChatConversation | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `PATCH` | `/api/v1/pasu/chat/conversations/{conversation_id}` | `editPasuChatConversation` | required:editPasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `DELETE` | `/api/v1/pasu/chat/conversations/{conversation_id}` | `trashPasuChatConversation` | required:trashPasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/defaults` | `getPasuChatDefaults` | required:getPasuChatDefaults | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `PUT` | `/api/v1/pasu/chat/defaults` | `setPasuChatDefaults` | required:setPasuChatDefaults | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `PUT` | `/api/v1/pasu/chat/defaults/firm` | `setPasuChatFirmPrompt` | required:setPasuChatFirmPrompt | admin | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/restore` | `restorePasuChatConversation` | required:restorePasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/seen` | `seePasuChatConversation` | required:seePasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/start` | `startPasuChat` | required:startPasuChat | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `GET` | `/api/v1/pasu/chat/prompts` | `getPasuChatPrompts` | required:getPasuChatPrompts | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `PUT` | `/api/v1/pasu/chat/prompts` | `setPasuChatPrompts` | required:setPasuChatPrompts | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `PUT` | `/api/v1/pasu/chat/prompts/firm` | `setPasuChatFirmPrompts` | required:setPasuChatFirmPrompts | admin | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/files` | `addPasuChatFile` | required:addPasuChatFile | admin, attorney, staff | pasu_chat:write, files:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/messages` | `sendPasuChatMessage` | required:sendPasuChatMessage | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/models` | `listPasuChatModels` | required:listPasuChatModels | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `GET` | `/api/v1/pasu/chat/voice` | `getPasuChatVoice` | required:getPasuChatVoice | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/voice` | `typePasuChatVoice` | required:typePasuChatVoice | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/oversight` | `listPasuChatOversight` | required:listPasuChatOversight | admin | pasu_chat:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/shares` | `sharePasuChatConversation` | required:sharePasuChatConversation | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `DELETE` | `/api/v1/pasu/chat/shares/{share_id}` | `revokePasuChatShare` | required:revokePasuChatShare | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/filing` | `filePasuChatTranscript` | required:filePasuChatTranscript | admin, attorney, staff | pasu_chat:write, pasu_chat:read, files:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/conversations/{conversation_id}/task-candidates` | `searchPasuChatTaskCandidates` | required:searchPasuChatTaskCandidates | admin, attorney, staff | pasu_chat:read, pasu_tasks:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/task-links` | `linkPasuChatTask` | required:linkPasuChatTask | admin, attorney, staff | pasu_chat:write, pasu_tasks:read |
| pasu-chat | `GET` | `/api/v1/pasu/chat/messages/{message_id}/stream` | `streamPasuChatMessage` | required:streamPasuChatMessage | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/messages/{message_id}/cancel` | `cancelPasuChatMessage` | required:cancelPasuChatMessage | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/messages/{message_id}/retry` | `retryPasuChatMessage` | required:retryPasuChatMessage | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `POST` | `/api/v1/pasu/chat/messages/{message_id}/offers/{offer_id}` | `answerPasuChatOffer` | required:answerPasuChatOffer | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/conversations/{conversation_id}/making` | `getPasuChatMaking` | required:getPasuChatMaking | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/conversations/{conversation_id}/making` | `makePasuChatMedia` | required:makePasuChatMedia | admin, attorney, staff | pasu_chat:write |
| pasu-chat | `GET` | `/api/v1/pasu/chat/making` | `startPasuChatMaking` | required:startPasuChatMaking | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `GET` | `/api/v1/pasu/chat/messages/{message_id}/media` | `getPasuChatMedia` | required:getPasuChatMedia | admin, attorney, staff | pasu_chat:read, files:read |
| pasu-chat | `POST` | `/api/v1/pasu/chat/messages/{message_id}/media/filing` | `filePasuChatMedia` | required:filePasuChatMedia | admin, attorney, staff | pasu_chat:write, pasu_chat:read, files:write |
| ai | `GET` | `/api/v1/pasu/connections` | `getPasuConnections` | required:getPasuConnections | admin | ai:admin |
| ai | `POST` | `/api/v1/pasu/connections` | `addPasuConnection` | required:addPasuConnection | admin | ai:admin |
| ai | `PATCH` | `/api/v1/pasu/connections/{connection_id}` | `updatePasuConnection` | required:updatePasuConnection | admin | ai:admin |
| ai | `DELETE` | `/api/v1/pasu/connections/{connection_id}` | `removePasuConnection` | required:removePasuConnection | admin | ai:admin |
| ai | `POST` | `/api/v1/pasu/connections/{connection_id}/look` | `lookAtPasuConnection` | required:lookAtPasuConnection | admin | ai:admin |
| ai | `POST` | `/api/v1/pasu/connections/{connection_id}/sign-in` | `startPasuConnectionSignIn` | required:startPasuConnectionSignIn | admin | ai:admin |
| ai | `GET` | `/api/v1/pasu/connections/{connection_id}/uses` | `getPasuConnectionUses` | required:getPasuConnectionUses | admin | ai:admin |
| pasu-chat | `GET` | `/api/v1/pasu/chat/connections` | `getPasuChatConnections` | required:getPasuChatConnections | admin, attorney, staff | pasu_chat:read |
| pasu-chat | `PUT` | `/api/v1/pasu/chat/conversations/{conversation_id}/connections` | `choosePasuChatConnections` | required:choosePasuChatConnections | admin, attorney, staff | pasu_chat:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots` | `listPasuBots` | required:listPasuBots | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `POST` | `/api/v1/pasu/bots` | `createPasuBot` | required:createPasuBot | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/{bot_id}` | `getPasuBot` | required:getPasuBot | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `PATCH` | `/api/v1/pasu/bots/{bot_id}` | `updatePasuBot` | required:updatePasuBot | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/pictures/{bot_id}` | `getPasuBotPicture` | required:getPasuBotPicture | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `PUT` | `/api/v1/pasu/bots/{bot_id}/selection` | `setPasuBotSelection` | required:setPasuBotSelection | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/models` | `listPasuBotModels` | required:listPasuBotModels | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `GET` | `/api/v1/pasu/bots/runtime` | `getPasuBotRuntime` | required:getPasuBotRuntime | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `PUT` | `/api/v1/pasu/bots/policy` | `updatePasuBotPolicy` | required:updatePasuBotPolicy | admin | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/runs` | `listPasuBotRuns` | required:listPasuBotRuns | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `POST` | `/api/v1/pasu/bots/{bot_id}/runs` | `startPasuBotRun` | required:startPasuBotRun | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/runs/{run_id}` | `getPasuBotRun` | required:getPasuBotRun | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `POST` | `/api/v1/pasu/bots/runs/{run_id}/cancel` | `cancelPasuBotRun` | required:cancelPasuBotRun | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/bots/runs/{run_id}/approve` | `decidePasuBotApproval` | required:decidePasuBotApproval | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/bots/runs/{run_id}/resume` | `resumePasuBotRun` | required:resumePasuBotRun | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/bots/runs/{run_id}/retry` | `retryPasuBotRun` | required:retryPasuBotRun | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/schedules` | `listPasuSchedules` | required:listPasuSchedules | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `POST` | `/api/v1/pasu/schedules` | `createPasuSchedule` | required:createPasuSchedule | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `PUT` | `/api/v1/pasu/schedules/{schedule_id}` | `updatePasuSchedule` | required:updatePasuSchedule | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `DELETE` | `/api/v1/pasu/schedules/{schedule_id}` | `deletePasuSchedule` | required:deletePasuSchedule | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/schedules/{schedule_id}/run` | `runPasuSchedule` | required:runPasuSchedule | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/bots/icm` | `listPasuBotICM` | required:listPasuBotICM | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `PUT` | `/api/v1/pasu/bots/icm` | `putPasuBotICM` | required:putPasuBotICM | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/meetings` | `listPasuMeetings` | required:listPasuMeetings | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `POST` | `/api/v1/pasu/meetings` | `startPasuMeeting` | required:startPasuMeeting | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `GET` | `/api/v1/pasu/meetings/{meeting_id}` | `getPasuMeeting` | required:getPasuMeeting | admin, attorney, staff | pasu_bots:read |
| pasu-bots | `DELETE` | `/api/v1/pasu/meetings/{meeting_id}` | `deletePasuMeeting` | required:deletePasuMeeting | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `PUT` | `/api/v1/pasu/meetings/{meeting_id}/pieces/{piece}` | `hearPasuMeetingPiece` | required:hearPasuMeetingPiece | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/meetings/{meeting_id}/voices` | `namePasuMeetingVoice` | required:namePasuMeetingVoice | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/meetings/{meeting_id}/end` | `endPasuMeeting` | required:endPasuMeeting | admin, attorney, staff | pasu_bots:write |
| pasu-bots | `POST` | `/api/v1/pasu/meetings/{meeting_id}/cards` | `decidePasuMeetingCards` | required:decidePasuMeetingCards | admin, attorney, staff | pasu_bots:write |
| pasu-projects | `GET` | `/api/v1/pasu/projects` | `listPasuProjects` | required:listPasuProjects | admin, attorney, staff | pasu_projects:read |
| pasu-projects | `POST` | `/api/v1/pasu/projects` | `createPasuProject` | required:createPasuProject | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `GET` | `/api/v1/pasu/projects/{project_id}` | `getPasuProject` | required:getPasuProject | admin, attorney, staff | pasu_projects:read |
| pasu-projects | `PATCH` | `/api/v1/pasu/projects/{project_id}` | `updatePasuProject` | required:updatePasuProject | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/entities` | `addPasuProjectEntity` | required:addPasuProjectEntity | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/related-matters` | `linkPasuProjectRelatedMatter` | required:linkPasuProjectRelatedMatter | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `DELETE` | `/api/v1/pasu/projects/{project_id}/related-matters/{matter_id}` | `unlinkPasuProjectRelatedMatter` | required:unlinkPasuProjectRelatedMatter | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/sources` | `linkPasuProjectSource` | required:linkPasuProjectSource | admin, attorney, staff | pasu_projects:write, files:read |
| pasu-projects | `DELETE` | `/api/v1/pasu/projects/{project_id}/sources/{source_id}` | `removePasuProjectSource` | required:removePasuProjectSource | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `GET` | `/api/v1/pasu/projects/{project_id}/messages` | `listPasuProjectMessages` | required:listPasuProjectMessages | admin, attorney, staff | pasu_projects:read |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/messages` | `postPasuProjectMessage` | required:postPasuProjectMessage | admin, attorney, staff | pasu_projects:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/tasks` | `linkPasuProjectTask` | required:linkPasuProjectTask | admin, attorney, staff | pasu_projects:write, pasu_tasks:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/tasks/{task_id}/handoff` | `handoffPasuProjectTask` | required:handoffPasuProjectTask | admin, attorney, staff | pasu_projects:write, pasu_inbox:write |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/chats` | `launchPasuProjectChat` | required:launchPasuProjectChat | admin, attorney, staff | pasu_projects:read, pasu_chat:write, files:read |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/runs` | `runPasuProjectAssistant` | required:runPasuProjectAssistant | admin, attorney, staff | pasu_projects:write, pasu_bots:write, files:read |
| pasu-projects | `GET` | `/api/v1/pasu/projects/{project_id}/drafts` | `listPasuProjectDrafts` | required:listPasuProjectDrafts | admin, attorney, staff | pasu_projects:read |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/drafts/{draft_id}/resume` | `resumePasuProjectDraft` | required:resumePasuProjectDraft | admin, attorney, staff | pasu_projects:write, pasu_bots:write, files:read |
| pasu-projects | `POST` | `/api/v1/pasu/projects/{project_id}/drafts/{draft_id}/promote` | `promotePasuProjectDraft` | required:promotePasuProjectDraft | admin, attorney, staff | pasu_projects:write, files:write |

Operations: 713.
