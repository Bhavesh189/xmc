-- Copyright 2026 Google LLC
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--      http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- Storage-only heartbeat column recording the latest healthy reconcile tick for a STUDY
-- experiment. Nullable with no DEFAULT (same invariant as 018 and 024: avoids emulator
-- re-applying defaults on partial Update mutations) and not mirrored in Experiment or
-- ExperimentStatus protos, so no ALTER PROTO BUNDLE UPDATE is required.
ALTER TABLE Experiments ADD COLUMN LastReconcileTime TIMESTAMP;
