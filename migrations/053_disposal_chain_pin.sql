-- 053: a disposal remembers the version of the disposal approval chain it
-- started on.
--
-- With APPROVAL_CHAINS_FROM_DB on, the tier bands live in platform-go's
-- chainstore and change by draft and confirm. chain_key is the pinned version
-- ("disposal@2") a new request is judged on until it closes. Blank means it
-- started on wh_disposal_approval_tiers, which is where it keeps reading from.
-- Re-runnable.

ALTER TABLE wh_asset_disposals ADD COLUMN IF NOT EXISTS chain_key TEXT NOT NULL DEFAULT '';
