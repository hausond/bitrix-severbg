from enum import StrEnum


class RequestStatus(StrEnum):
    CHECKING = "checking"
    CLOSING_REQUEST = "closing_request"
    COMMENTING = "commenting"
    DONE = "done"
    EMAILING = "emailing"
    EMAILING_RESIDENT = "emailing_resident"
    FAILED = "failed"
    MOVING_STAGE = "moving_stage"
    NEW = "new"
    PASS = "pass"
    PROVISIONING = "provisioning"
    REQUESTING_REVIEW = "requesting_review"
    REQUESTING_RIGHTS = "requesting_rights"
    REQUESTING_USER = "requesting_user"
    REVIEW = "review"
    SETTING_PASSWORD = "setting_password"
    WAITING_DOCUMENTS = "waiting_documents"
    WAITING_IPEYE_USER = "waiting_ipeye_user"

    def __str__(self) -> str:
        return str(self.value)
