# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Wraps VizierServicer.SuggestTrials to clear JAX compilation caches after each suggestion.

OSS Vizier's DEFAULT Gaussian-process designer grows JAX compilation caches by roughly 100 MB per
suggestion, which exhausts container memory unless cleared after every SuggestTrials call.
Kept free of google-vizier and jax imports so it can be unit tested without them.
"""

import logging
from collections.abc import Callable
from typing import Any

_LOGGER = logging.getLogger(__name__)


def install_suggest_cache_clear(
    servicer_cls: type[Any],
    clear_caches: Callable[[], None],
) -> None:
    """Wraps servicer_cls.SuggestTrials so clear_caches runs after every call.

    Must run before DefaultVizierServer is constructed, because gRPC binds servicer methods at
    registration time.

    Args:
        servicer_cls: VizierServicer class whose SuggestTrials method should be wrapped.
        clear_caches: Zero-argument callback (e.g., jax.clear_caches) called in a finally block.
    """
    suggest_trials = servicer_cls.SuggestTrials

    def cache_clearing_suggest_trials(
        servicer: Any,
        request: Any,
        context: Any = None,
    ) -> Any:
        try:
            return suggest_trials(servicer, request, context)
        finally:
            try:
                clear_caches()
            except Exception:
                _LOGGER.warning(
                    "Failed to clear caches after SuggestTrials",
                    exc_info=True,
                )

    servicer_cls.SuggestTrials = cache_clearing_suggest_trials
