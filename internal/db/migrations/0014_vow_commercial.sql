-- Commercial listings in the VOW mirror, for the restaurant farm
-- (tools/resto_farm).
--
-- PropTx's VOW feed keeps no expired, terminated or closed commercial
-- listings: they simply disappear. Reconcile already marks vanished active
-- listings gone; gone_at records when, and conditional ("Active Under
-- Contract") listings are now checked too. A listing that comes back clears
-- both.
ALTER TABLE vow_listings ADD COLUMN gone_at timestamptz;
UPDATE vow_listings SET gone_at = updated_at WHERE gone;

-- The mirror now also downloads BusinessType, BusinessName, ListOfficeName,
-- ExpirationDate and DaysOnMarket. Forgetting the cursor makes it read the
-- whole feed once more (about 90 seconds for Ottawa) so every record has
-- them. /v1/vow/search answers 503 until that read ends; the market reports
-- use PropTx for that short while, as they do whenever the engine can't answer.
DELETE FROM vow_state WHERE k = 'cursor';
